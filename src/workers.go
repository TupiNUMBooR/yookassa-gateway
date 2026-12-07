// workers.go
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tupinumboor/go-http-log"
	"github.com/tupinumboor/go-logger"
)

const (
	minPollInterval = 200 * time.Millisecond
	maxDelay        = 60 * time.Second
	idleInterval    = 30 * time.Second
)

func pollBase(createdAt int64, now time.Time) time.Duration {
	age := now.Sub(time.UnixMilli(createdAt))
	switch {
	case age < 2*time.Minute:
		return 2 * time.Second
	case age < 10*time.Minute:
		return 5 * time.Second
	case age < 30*time.Minute:
		return 15 * time.Second
	case age < 2*time.Hour:
		return 30 * time.Second
	default:
		return time.Minute
	}
}
func pollDelay(base time.Duration, multiplier int) time.Duration {
	return min(base*time.Duration(multiplier), maxDelay)
}
func nextMultiplier(m int) int { return min(m*2, 32) }
func nextCallbackDelay(old int64) time.Duration {
	if old <= 0 {
		return time.Second
	}
	return min(time.Duration(old)*time.Second*2, maxDelay)
}
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
func wait(ctx context.Context, wake <-chan struct{}, delay time.Duration) bool {
	timer := time.NewTimer(max(delay, 0))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-timer.C:
		return true
	}
}

type service struct {
	store                  *storage
	gateway                *gateway
	callbackClient         *http.Client
	pollWake, callbackWake chan struct{}
}

func newService(s *storage, g *gateway) *service {
	return &service{store: s, gateway: g, callbackClient: httplog.Client(httpClient()), pollWake: make(chan struct{}, 1), callbackWake: make(chan struct{}, 1)}
}
func (s *service) wakeWorkers() { signal(s.pollWake); signal(s.callbackWake) }

func (s *service) poll(ctx context.Context) error {
	multiplier := 1
	var lastSweep, nextPoll time.Time
	for ctx.Err() == nil {
		now := time.Now()
		if now.Sub(lastSweep) >= idleInterval {
			count, err := s.store.expireCreating(ctx, now)
			if err != nil {
				return err
			}
			if count > 0 {
				logger.Error("Creation result unresolved for %d payment(s)", count)
			}
			lastSweep = now
		}
		r, err := s.store.next(ctx, polling)
		if errors.Is(err, sql.ErrNoRows) {
			if !wait(ctx, s.pollWake, idleInterval) {
				break
			}
			continue
		}
		if err != nil {
			return err
		}
		if delay := time.Until(time.UnixMilli(r.NextAttempt)); delay > 0 {
			if !wait(ctx, s.pollWake, min(delay, idleInterval)) {
				break
			}
			continue
		}
		var req paymentRequest
		var previous paymentInfo
		if err = json.Unmarshal(r.Request, &req); err != nil {
			return err
		}
		if err = json.Unmarshal(r.Payment, &previous); err != nil {
			return err
		}
		// Wake signals must not bypass the minimum interval between requests.
		if delay := time.Until(nextPoll); delay > 0 {
			if !wait(ctx, nil, delay) {
				break
			}
		}
		if ctx.Err() != nil {
			break
		}
		nextPoll = time.Now().Add(minPollInterval)
		raw, err := s.gateway.get(ctx, previous.ID)
		var p paymentInfo
		if err == nil {
			p, err = validatePayment(raw, req, previous.ID)
		}
		if ctx.Err() != nil {
			break
		}
		now = time.Now()
		if err != nil {
			var upstream *upstreamError
			if errors.As(err, &upstream) && (upstream.Status == 400 || upstream.Status == 404 || upstream.Status == 422) {
				logger.Error("Polling failed: key=%s: %v", r.Key, err)
				if err = s.store.postpone(ctx, r, now.Add(maxDelay), 0); err != nil {
					return err
				}
				continue
			}
			multiplier = nextMultiplier(multiplier)
			delay := pollDelay(pollBase(r.CreatedAt, now), multiplier)
			logger.Error("Polling failed: key=%s: %v", r.Key, err)
			if err = s.store.postpone(ctx, r, now.Add(delay), 0); err != nil {
				return err
			}
			// No wake signal may bypass the global upstream backoff.
			if !wait(ctx, nil, delay) {
				break
			}
			continue
		}
		multiplier = 1
		logger.Debug("Payment polled: key=%s status=%s", r.Key, p.Status)
		if err = s.store.savePayment(ctx, r, raw, p, now); err != nil {
			return err
		}
		if terminal(p) {
			logPaymentStatus(r.Key, p)
			signal(s.callbackWake)
		}
	}
	return ctx.Err()
}

func logPaymentStatus(key string, p paymentInfo) {
	switch p.Status {
	case "succeeded":
		logger.Success("Payment succeeded: key=%s amount=%s %s", key, p.Amount.Value, p.Amount.Currency)
	case "canceled":
		logger.Info("Payment canceled: key=%s reason=%s", key, p.CancellationDetails.Reason)
	}
}

type callbackEvent struct {
	Key     string          `json:"idempotency_key"`
	Request json.RawMessage `json:"request"`
	Payment json.RawMessage `json:"payment"`
}

func (s *service) sendCallback(ctx context.Context, r record) error {
	var req paymentRequest
	if err := json.Unmarshal(r.Request, &req); err != nil {
		return err
	}
	body, err := json.Marshal(callbackEvent{r.Key, r.Request, r.Payment})
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, req.CallbackURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("invalid callback URL: url=%q", req.CallbackURL)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	res, err := s.callbackClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("callback request failed: url=%q", req.CallbackURL)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("callback HTTP %d: url=%q", res.StatusCode, req.CallbackURL)
	}
	return nil
}
func (s *service) dispatch(ctx context.Context) error {
	for ctx.Err() == nil {
		r, err := s.store.next(ctx, delivering)
		if errors.Is(err, sql.ErrNoRows) {
			if !wait(ctx, s.callbackWake, idleInterval) {
				break
			}
			continue
		}
		if err != nil {
			return err
		}
		if delay := time.Until(time.UnixMilli(r.NextAttempt)); delay > 0 {
			if !wait(ctx, s.callbackWake, min(delay, idleInterval)) {
				break
			}
			continue
		}
		err = s.sendCallback(ctx, r)
		if ctx.Err() != nil {
			break
		}
		now := time.Now()
		if err != nil {
			delay := nextCallbackDelay(r.CallbackDelay)
			logger.Error("Callback failed: key=%s: %v", r.Key, err)
			if err = s.store.postpone(ctx, r, now.Add(delay), int64(delay/time.Second)); err != nil {
				return err
			}
			continue
		}
		if err = s.store.delivered(ctx, r, now); err != nil {
			return err
		}
		logger.Info("Callback delivered: key=%s", r.Key)
	}
	return ctx.Err()
}
