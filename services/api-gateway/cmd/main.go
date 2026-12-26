package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/balance"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/httpserver"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/middleware"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/redact"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
	"github.com/hieuvu0611/commercelab-retail-be/services/api-gateway/internal/proxy"
)

type Options struct {
	SearchLimit ratelimit.Limiter
	OrderLimit  ratelimit.Limiter
}

func NewServer(proxyRouter *proxy.Router, redisConnected bool, options ...Options) http.Handler {
	mux := http.NewServeMux()

	mux.Handle("GET /metrics", telemetry.DefaultRegistry().Handler())

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, http.StatusOK, "api-gateway healthy", map[string]any{
			"service":        "api-gateway",
			"redisAddr":      config.EnvOrDefault("REDIS_ADDR", "localhost:6379"),
			"redisConnected": redisConnected,
		}, nil)
	})

	// Every other API goes to the downstream services. Only the public allowlist may skip authentication;
	// anything else needs a valid access token, which the service then verifies again itself.
	var selected Options
	for _, option := range options {
		selected = option
	}
	authenticatedProxy := auth.RequireAuth(withOrderLimit(selected.OrderLimit, proxyRouter))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if isPublic(r.Method, r.URL.Path) {
			proxyRouter.ServeHTTP(w, r)
			return
		}
		authenticatedProxy.ServeHTTP(w, r)
	})

	return middleware.Chain(withSearchLimit(selected.SearchLimit, mux))
}

// Config is the typed start-up configuration of the API gateway.
type Config struct {
	Port            string
	RedisAddr       string
	RedisPass       string
	TrustedProxies  []netip.Prefix
	SearchPerMinute int
	OrdersPerMinute int
	UpstreamTimeout time.Duration
}

const upstreamTimeoutEnv = "GATEWAY_UPSTREAM_TIMEOUT"

func parseUpstreamTimeout(raw string) (time.Duration, error) {
	if raw == "" {
		return proxy.DefaultUpstreamTimeout, nil
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout < time.Second {
		return 0, fmt.Errorf("%s must be a duration of at least 1s", upstreamTimeoutEnv)
	}
	return timeout, nil
}

// loadConfig reads and validates the environment, including the mandatory JWT secrets.
// It also installs the secrets into pkg/auth. Every problem is reported in one error.
func loadConfig() (Config, error) {
	l := config.NewLoader()
	auth.LoadSecrets(l)
	cfg := Config{
		Port:            l.Optional("API_GATEWAY_PORT", "8080"),
		RedisAddr:       l.Optional("REDIS_ADDR", "localhost:6379"),
		RedisPass:       l.Optional("REDIS_PASSWORD", ""),
		SearchPerMinute: l.Count("SEARCH_RATE_LIMIT_PER_MINUTE", defaultSearchPerMinute),
		OrdersPerMinute: l.Count("ORDER_ADMISSION_PER_MINUTE", defaultOrdersPerMinute),
	}
	trusted, trustedErr := parseTrustedProxies(l.Optional("TRUSTED_PROXY_CIDRS", ""))
	cfg.TrustedProxies = trusted
	upstream, upstreamErr := parseUpstreamTimeout(l.Optional(upstreamTimeoutEnv, ""))
	cfg.UpstreamTimeout = upstream
	return cfg, errors.Join(l.Err(), trustedErr, upstreamErr)
}

func main() {
	redact.InstallDefaultLogger()
	tracer := telemetry.Configure("api-gateway", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	defer func() { _ = tracer.Shutdown(context.Background()) }()
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("[api-gateway] %v", err)
	}
	port, redisAddr, redisPass := cfg.Port, cfg.RedisAddr, cfg.RedisPass

	redisClient, err := db.ConnectRedis(context.Background(), redisAddr, redisPass)
	if err := dependency.CheckStartup("api-gateway", "redis", err); err != nil {
		log.Fatal(err)
	}
	if redisClient != nil {
		defer func() { _ = redisClient.Close() }()
	}

	proxyRouter := proxy.NewRouter(proxy.DefaultTargetsFromEnv())
	proxyRouter.Transport = balance.New(proxy.NewTransport(cfg.UpstreamTimeout), nil)

	log.Printf("[api-gateway] listening on :%s (redisConnected: %v)", port, redisClient != nil)
	if err := httpserver.ListenAndServe(":"+port, withClientAddress(cfg.TrustedProxies, NewServer(proxyRouter, redisClient != nil,
		Options{
			SearchLimit: newSearchLimiter(redisClient, cfg.SearchPerMinute),
			OrderLimit:  newOrderLimiter(redisClient, cfg.OrdersPerMinute),
		}))); err != nil {
		log.Fatal(err)
	}
}
