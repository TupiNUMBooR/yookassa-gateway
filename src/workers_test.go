// workers_test.go
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPollBase(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	for _, tc := range []struct{ age, want time.Duration }{
		{0, 2 * time.Second},
		{2*time.Minute - time.Millisecond, 2 * time.Second},
		{2 * time.Minute, 5 * time.Second},
		{10*time.Minute - time.Millisecond, 5 * time.Second},
		{10 * time.Minute, 15 * time.Second},
		{30*time.Minute - time.Millisecond, 15 * time.Second},
		{30 * time.Minute, 30 * time.Second},
		{2*time.Hour - time.Millisecond, 30 * time.Second},
		{2 * time.Hour, time.Minute},
	} {
		if got := pollBase(now.Add(-tc.age).UnixMilli(), now); got != tc.want {
			t.Errorf("age=%s: got %s, want %s", tc.age, got, tc.want)
		}
	}
}

func TestSendCallbackErrorsIncludeURL(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/rejected" {
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody}, nil
		}
		return nil, errors.New("test transport failure")
	})}
	s := &service{callbackClient: client}
	for _, tc := range []struct{ name, url, want string }{
		{"transport failure", "http://app:8080/events", "callback request failed"},
		{"HTTP error", "http://app:8080/rejected", "callback HTTP 500"},
		{"invalid URL", "http://app/%zz", "invalid callback URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.callbackURL = tc.url
			raw, err := json.Marshal(paymentRequest{})
			if err != nil {
				t.Fatal(err)
			}
			err = s.sendCallback(t.Context(), record{Request: raw})
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.url) {
				t.Fatalf("sendCallback error = %v, want %q and %q", err, tc.want, tc.url)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWorkersStopOnStorageFailure(t *testing.T) {
	store := testStore(t)
	if err := store.db.Close(); err != nil {
		t.Fatal(err)
	}
	s := newService(store, nil)
	for _, tc := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"poll", s.poll},
		{"dispatch", s.dispatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := tc.run(ctx); err == nil || !strings.Contains(err.Error(), "database is closed") {
				t.Fatalf("worker error = %v, want closed database error", err)
			}
		})
	}
}

func TestPollPostponesUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		retryDelay time.Duration
	}{
		{"missing upstream payment", http.StatusNotFound, maxDelay},
		{"temporary upstream failure", http.StatusServiceUnavailable, 4 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer upstream.Close()
			store := testStore(t)
			s := newService(store, &gateway{upstream.URL, "shop", "secret", httpClient()})
			req, raw, err := decodeRequest(strings.NewReader(sampleRequest))
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if _, claim, err := store.reserve(t.Context(), "expired", raw, now.Add(-24*time.Hour)); err != nil || !claim {
				t.Fatalf("reserve expired: claim=%t err=%v", claim, err)
			}
			r, claim, err := store.reserve(t.Context(), "key", raw, now)
			if err != nil || !claim {
				t.Fatalf("reserve: claim=%t err=%v", claim, err)
			}
			p, err := validatePayment([]byte(samplePayment), req, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.savePayment(t.Context(), r, []byte(samplePayment), p, now); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			done := make(chan error, 1)
			go func() { done <- s.poll(ctx) }()
			defer func() {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("poll stopped with %v", err)
				}
			}()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				next, err := store.next(ctx, polling)
				if err != nil {
					t.Fatal(err)
				}
				if next.NextAttempt > millis(now) {
					if next.NextAttempt < millis(now.Add(tc.retryDelay)) || next.NextAttempt > millis(time.Now().Add(tc.retryDelay)) {
						t.Fatalf("retry time = %s, want about %s in the future", time.UnixMilli(next.NextAttempt), tc.retryDelay)
					}
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("poll did not postpone the payment")
				case <-ticker.C:
				}
			}
			var status string
			if err := store.db.QueryRow("SELECT status FROM payments WHERE idempotency_key='expired'").Scan(&status); err != nil || status != unresolved {
				t.Fatalf("expired payment status = %q, err=%v", status, err)
			}
		})
	}
}
