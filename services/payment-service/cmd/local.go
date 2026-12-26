package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/attempt"
)

const (
	localEnabledEnv            = "LOCAL_PAYMENT_ENABLED"
	localFailurePercentEnv     = "LOCAL_PAYMENT_FAILURE_PERCENT"
	localDelayEnv              = "LOCAL_PAYMENT_DELAY_MS"
	defaultLocalFailurePercent = 30
	defaultLocalDelayMs        = 2500
	maxLocalDelayMs            = 8000

	modeLocal     = "local"
	modeSimulator = "simulator"
	modeNone      = "none"
)

type LocalPayment struct {
	Enabled        bool
	FailurePercent int
	Delay          time.Duration
	Roll           func() int
}

func loadLocalPayment(getenv func(string) string) (LocalPayment, error) {
	percent, err := boundedInt(getenv, localFailurePercentEnv, defaultLocalFailurePercent, 100)
	if err != nil {
		return LocalPayment{}, err
	}
	delayMs, err := boundedInt(getenv, localDelayEnv, defaultLocalDelayMs, maxLocalDelayMs)
	if err != nil {
		return LocalPayment{}, err
	}
	return LocalPayment{
		Enabled:        getenv(localEnabledEnv) == "true",
		FailurePercent: percent,
		Delay:          time.Duration(delayMs) * time.Millisecond,
	}, nil
}

func requireSandbox(environment string, simulator, localEnabled, simulatedAllowed bool) error {
	if !simulator && !localEnabled {
		return nil
	}
	if environment == "dev" || environment == "staging" {
		return nil
	}
	if environment == config.ProductionEnv && simulatedAllowed && !simulator {
		return nil
	}
	return errors.New("simulated payments need APP_ENV=dev or APP_ENV=staging")
}

func boundedInt(getenv func(string) string, name string, fallback, max int) (int, error) {
	raw := getenv(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 || value > max {
		return 0, fmt.Errorf("%s must be a whole number from 0 to %d", name, max)
	}
	return value, nil
}

func (l LocalPayment) outcome() attempt.Outcome {
	roll := l.Roll
	if roll == nil {
		roll = func() int { return rand.IntN(100) }
	}
	if roll() < l.FailurePercent {
		return attempt.OutcomeFailed
	}
	return attempt.OutcomeCaptured
}

func (a *attemptAPI) config(w http.ResponseWriter, _ *http.Request) {
	mode := modeNone
	switch {
	case a.opts.Local.Enabled:
		mode = modeLocal
	case a.opts.SimulatorEnabled:
		mode = modeSimulator
	}
	response.JSON(w, http.StatusOK, "Payment configuration", map[string]string{"mode": mode}, nil)
}

func (a *attemptAPI) processLocal(w http.ResponseWriter, r *http.Request) {
	if !a.opts.Local.Enabled {
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Not found", nil)
		return
	}
	cur, ok := a.own(w, r)
	if !ok {
		return
	}
	if cur.Status != attempt.StatusProcessing {
		a.notifyOrder(r, cur)
		response.JSON(w, http.StatusOK, "Payment already processed", cur, nil)
		return
	}
	select {
	case <-time.After(a.opts.Local.Delay):
	case <-r.Context().Done():
		return
	}
	updated, _, err := a.store.Apply(r.Context(), cur.AttemptID, a.opts.Local.outcome(), cur.AmountVND, "local-"+cur.AttemptID)
	if errors.Is(err, attempt.ErrFinalOutcome) {
		updated, err = a.store.Get(context.WithoutCancel(r.Context()), cur.AttemptID)
	}
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.notifyOrder(r, updated)
	response.JSON(w, http.StatusOK, "Payment processed", updated, nil)
}
