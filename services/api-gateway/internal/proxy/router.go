package proxy

import (
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
)

type ServiceTargets struct {
	IAM          string
	Catalog      string
	Inventory    string
	Order        string
	Payment      string
	Fulfillment  string
	Ledger       string
	Backoffice   string
	Notification string
}

func DefaultTargetsFromEnv() ServiceTargets {
	return ServiceTargets{
		IAM:          config.EnvOrDefault("IAM_SERVICE_URL", "http://localhost:8087"),
		Catalog:      config.EnvOrDefault("CATALOG_SERVICE_URL", "http://localhost:8081"),
		Inventory:    config.EnvOrDefault("INVENTORY_SERVICE_URL", "http://localhost:8082"),
		Order:        config.EnvOrDefault("ORDER_SERVICE_URL", "http://localhost:8083"),
		Payment:      config.EnvOrDefault("PAYMENT_SERVICE_URL", "http://localhost:8084"),
		Fulfillment:  config.EnvOrDefault("FULFILLMENT_SERVICE_URL", "http://localhost:8085"),
		Ledger:       config.EnvOrDefault("LEDGER_SERVICE_URL", "http://localhost:8086"),
		Backoffice:   config.EnvOrDefault("BACKOFFICE_SERVICE_URL", "http://localhost:8088"),
		Notification: config.EnvOrDefault("NOTIFICATION_SERVICE_URL", "http://localhost:8089"),
	}
}

const (
	DefaultUpstreamTimeout = 30 * time.Second
	dialTimeout            = 3 * time.Second
)

func NewTransport(responseHeaderTimeout time.Duration) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	transport.MaxIdleConnsPerHost = 16
	return transport
}

func isUpstreamTimeout(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type Router struct {
	targets   ServiceTargets
	Transport http.RoundTripper
}

func NewRouter(targets ServiceTargets) *Router {
	return &Router{targets: targets, Transport: NewTransport(DefaultUpstreamTimeout)}
}

func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Identity headers are never trusted: services verify the Bearer token themselves, so the gateway
	// removes any X-User-* / X-Warehouse-Scope header a client sends and does not add its own.
	r.Header.Del("X-User-ID")
	r.Header.Del("X-User-Role")
	r.Header.Del("X-Warehouse-Scope")
	// The service-to-service secret only travels between services; a client must never be able to present one.
	r.Header.Del("X-Internal-Token")
	// The reverse proxy appends the real peer address to X-Forwarded-For; anything a client put there is dropped
	// first so services can trust the last entry (sign-in rate limiting relies on it).
	r.Header.Del("X-Forwarded-For")

	targetBase := rt.resolveTarget(r.URL.Path)
	if targetBase == "" {
		response.Error(w, r, http.StatusNotFound, "ROUTE_NOT_FOUND", "No service handles the path "+r.URL.Path, nil)
		return
	}

	parsedURL, err := url.Parse(targetBase)
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "INVALID_UPSTREAM_URL", err.Error(), nil)
		return
	}

	proxy := httputil.NewSingleHostReverseProxy(parsedURL)
	proxy.ModifyResponse = func(res *http.Response) error {
		res.Header.Del("X-Correlation-ID")
		res.Header.Del("Traceparent")
		// The gateway answers CORS itself. Every service adds the same headers, and a browser rejects a
		// response that carries more than one Access-Control-Allow-Origin value.
		for _, header := range []string{
			"Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers",
			"Access-Control-Allow-Credentials", "Access-Control-Expose-Headers", "Access-Control-Max-Age",
		} {
			res.Header.Del(header)
		}
		return nil
	}
	proxy.Transport = rt.Transport
	proxy.ErrorHandler = func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
		if isUpstreamTimeout(proxyErr) {
			response.Error(rw, req, http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT", "The service did not answer in time", nil)
			return
		}
		response.Error(rw, req, http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "The service is temporarily unavailable: "+proxyErr.Error(), nil)
	}
	proxy.ServeHTTP(w, r)
}

func (rt *Router) resolveTarget(path string) string {
	switch {
	case strings.HasPrefix(path, "/api/v1/admin/categories") || strings.HasPrefix(path, "/api/v1/admin/products") || strings.HasPrefix(path, "/api/v1/admin/skus") || strings.HasPrefix(path, "/api/v1/admin/prices") || strings.HasPrefix(path, "/api/v1/admin/search"):
		return rt.targets.Catalog
	case strings.HasPrefix(path, "/api/v1/admin/inventory") || strings.HasPrefix(path, "/api/v1/admin/procurement"):
		return rt.targets.Inventory
	case strings.HasPrefix(path, "/api/v1/admin/shipments") || (strings.HasPrefix(path, "/api/v1/admin/orders/") && strings.HasSuffix(path, "/shipments")):
		return rt.targets.Fulfillment
	case strings.HasPrefix(path, "/api/v1/admin/vouchers") || strings.HasPrefix(path, "/api/v1/admin/promotions") || strings.HasPrefix(path, "/api/v1/admin/orders") || strings.HasPrefix(path, "/api/v1/admin/pos"):
		return rt.targets.Order
	case strings.HasPrefix(path, "/api/v1/admin/ledger"):
		return rt.targets.Ledger
	case path == "/auth/refresh" || strings.HasPrefix(path, "/api/v1/auth") || strings.HasPrefix(path, "/api/v1/users") || strings.HasPrefix(path, "/api/v1/admin"):
		return rt.targets.IAM
	case strings.HasPrefix(path, "/api/v1/products") || strings.HasPrefix(path, "/api/v1/categories") || strings.HasPrefix(path, "/api/v1/quotes") || strings.HasPrefix(path, "/api/v1/carts"):
		return rt.targets.Catalog
	case strings.HasPrefix(path, "/api/v1/inventory"):
		return rt.targets.Inventory
	case strings.HasPrefix(path, "/api/v1/orders/") && strings.HasSuffix(path, "/tracking"):
		return rt.targets.Fulfillment // the customer's tracking of one order is a fulfillment read
	case strings.HasPrefix(path, "/api/v1/returns") || (strings.HasPrefix(path, "/api/v1/orders/") && strings.Contains(path, "/returns")):
		return rt.targets.Backoffice
	case strings.HasPrefix(path, "/api/v1/orders") || strings.HasPrefix(path, "/api/v1/vouchers") || strings.HasPrefix(path, "/api/v1/promotions"):
		return rt.targets.Order
	case strings.HasPrefix(path, "/api/v1/payments"):
		return rt.targets.Payment
	case strings.HasPrefix(path, "/api/v1/shipments"):
		return rt.targets.Fulfillment
	case strings.HasPrefix(path, "/api/v1/reconciliations"):
		return rt.targets.Ledger
	case strings.HasPrefix(path, "/api/v1/backoffice"):
		return rt.targets.Backoffice
	case strings.HasPrefix(path, "/api/v1/notifications"):
		return rt.targets.Notification
	default:
		return ""
	}
}
