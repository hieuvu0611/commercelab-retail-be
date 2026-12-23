package main

import (
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
)

const (
	defaultSearchPerMinute = 60
	searchWindow           = time.Minute
	productsPath           = "/api/v1/products"
)

func newSearchLimiter(client *redis.Client, perMinute int) ratelimit.Limiter {
	if client == nil || perMinute == 0 {
		return nil
	}
	return ratelimit.NewRedis(client, perMinute, searchWindow)
}

func isSearch(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		r.URL.Path == productsPath && strings.TrimSpace(r.URL.Query().Get("q")) != ""
}

func callerAddress(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func withSearchLimit(limiter ratelimit.Limiter, next http.Handler) http.Handler {
	if limiter == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isSearch(r) {
			next.ServeHTTP(w, r)
			return
		}
		key := ratelimit.KeyFor("search", "", callerAddress(r))
		allowed, err := limiter.Consume(r.Context(), key)
		if err != nil {
			log.Printf("[api-gateway] search limit unavailable, allowing the request: %v", err)
		}
		if err != nil || allowed {
			next.ServeHTTP(w, r)
			return
		}
		retryAfter := searchWindow
		if _, remaining, err := limiter.Blocked(r.Context(), key); err != nil {
			log.Printf("[api-gateway] search limit window unknown: %v", err)
		} else {
			retryAfter = remaining
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		response.Error(w, r, http.StatusTooManyRequests, "TOO_MANY_ATTEMPTS", "Too many searches; try again later", nil)
	})
}
