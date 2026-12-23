package main

import (
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
)

const (
	defaultOrdersPerMinute = 120
	orderWindow            = time.Minute
	ordersPath             = "/api/v1/orders"
)

func newOrderLimiter(client *redis.Client, perMinute int) ratelimit.Limiter {
	if client == nil || perMinute == 0 {
		return nil
	}
	return ratelimit.NewRedis(client, perMinute, orderWindow)
}

func withOrderLimit(limiter ratelimit.Limiter, next http.Handler) http.Handler {
	if limiter == nil {
		return next
	}
	key := ratelimit.KeyFor("order-admission", "", "global")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ordersPath {
			next.ServeHTTP(w, r)
			return
		}
		allowed, err := limiter.Consume(r.Context(), key)
		if err != nil {
			log.Printf("[api-gateway] order admission limit unavailable, allowing the request: %v", err)
		}
		if err != nil || allowed {
			next.ServeHTTP(w, r)
			return
		}
		retryAfter := orderWindow
		if _, remaining, err := limiter.Blocked(r.Context(), key); err != nil {
			log.Printf("[api-gateway] order admission window unknown: %v", err)
		} else {
			retryAfter = remaining
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		response.Error(w, r, http.StatusTooManyRequests, "ORDER_ADMISSION_LIMIT", "The shop is very busy. Please try again in a moment.", nil)
	})
}
