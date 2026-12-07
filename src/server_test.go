// server_test.go
package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCreateAndCallback(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); _, _ = w.Write([]byte(finalPayment)) }))
	defer upstream.Close()
	var cbCalls atomic.Int32
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e callbackEvent
		if json.NewDecoder(r.Body).Decode(&e) != nil || e.Key != "key" || !strings.Contains(string(e.Payment), `"extra":123`) {
			t.Error("bad callback")
		}
		if strings.Contains(string(e.Request), "return_url") || strings.Contains(string(e.Request), "callback_url") {
			t.Errorf("callback request includes configured URLs: %s", e.Request)
		}
		if cbCalls.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(204)
	}))
	defer callback.Close()
	s := newService(testStore(t), &gateway{upstream.URL, "shop", "secret", httpClient()})
	s.returnURL, s.callbackURL = "https://example.com", callback.URL
	raw := sampleRequest
	for _, code := range []int{201, 200} {
		r := httptest.NewRequest("POST", "/payments", strings.NewReader(raw))
		r.Header.Set("Idempotency-Key", "key")
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate creation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.dispatch(ctx) }()
	_, canonical, _ := decodeRequest(strings.NewReader(raw))
	for ctx.Err() == nil {
		r, _, err := s.store.reserve(ctx, "key", canonical, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(r.Request), "return_url") || strings.Contains(string(r.Request), "callback_url") {
			t.Errorf("stored request includes configured URLs: %s", r.Request)
		}
		if r.Status == completed {
			cancel()
			<-done
			if cbCalls.Load() != 2 {
				t.Fatal("callback not retried")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("callback not delivered")
}

func TestPollerTracksPendingPayment(t *testing.T) {
	var gets atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(samplePayment))
			return
		}
		gets.Add(1)
		_, _ = w.Write([]byte(finalPayment))
	}))
	defer upstream.Close()
	s := newService(testStore(t), &gateway{upstream.URL, "shop", "secret", httpClient()})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.poll(ctx) }()
	defer func() { cancel(); <-done }()
	r := httptest.NewRequest("POST", "/payments", strings.NewReader(sampleRequest))
	r.Header.Set("Idempotency-Key", "key")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != 201 {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	_, canonical, _ := decodeRequest(strings.NewReader(sampleRequest))
	for ctx.Err() == nil {
		record, _, err := s.store.reserve(ctx, "key", canonical, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if record.Status == delivering {
			if gets.Load() != 1 || string(record.Payment) != finalPayment {
				t.Fatal("unexpected polling result")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("poller did not wake and track payment")
}

func TestConcurrentCreate(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		_, _ = w.Write([]byte(samplePayment))
	}))
	defer upstream.Close()
	s := newService(testStore(t), &gateway{upstream.URL, "shop", "secret", httpClient()})
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/payments", strings.NewReader(sampleRequest))
		r.Header.Set("Idempotency-Key", "key")
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		return w
	}
	first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- request() }()
	<-started
	go func() { second <- request() }()
	select {
	case w := <-second:
		close(release)
		<-first
		t.Fatalf("duplicate returned before creation: %d %s", w.Code, w.Body.String())
	case <-time.After(250 * time.Millisecond):
	}
	close(release)
	a, b := <-first, <-second
	if a.Code != 201 || b.Code != 200 || a.Body.String() != b.Body.String() || calls.Load() != 1 {
		t.Fatalf("unexpected results: %d %s / %d %s, calls=%d", a.Code, a.Body, b.Code, b.Body, calls.Load())
	}
}

func TestPollerRateLimit(t *testing.T) {
	gets := make(chan time.Time, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(samplePayment))
			return
		}
		gets <- time.Now()
		_, _ = w.Write([]byte(finalPayment))
	}))
	defer upstream.Close()
	s := newService(testStore(t), &gateway{upstream.URL, "shop", "secret", httpClient()})
	for _, key := range []string{"first", "second"} {
		r := httptest.NewRequest("POST", "/payments", strings.NewReader(sampleRequest))
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != 201 {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
	}
	if _, err := s.store.db.Exec("UPDATE payments SET next_attempt_at=0 WHERE status='polling'"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	done := make(chan error, 1)
	go func() { done <- s.poll(ctx) }()
	defer func() { cancel(); <-done }()
	var first time.Time
	for i := 0; i < 2; i++ {
		select {
		case at := <-gets:
			if i == 0 {
				first = at
			} else if elapsed := at.Sub(first); elapsed < minPollInterval-20*time.Millisecond {
				t.Fatalf("poll requests too close: %s", elapsed)
			}
		case <-ctx.Done():
			t.Fatal("missing polling request")
		}
	}
}

func TestCreatePaymentRejectsInvalidRequests(t *testing.T) {
	handler := newService(nil, nil).routes()
	for _, tc := range []struct{ name, key, body, message string }{
		{"missing key", "", sampleRequest, "Idempotency-Key must contain 1 to 64 visible ASCII characters"},
		{"invalid body", "key", "{", "invalid JSON request"},
		{"oversized body", "key", strings.Repeat(" ", maxRequestBytes) + sampleRequest, "invalid JSON request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := requestPayment(handler, tc.key, tc.body)
			assertPaymentError(t, w, http.StatusBadRequest, tc.message)
		})
	}
}

func TestCreatePaymentUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name         string
		upstreamCode int
		body         string
		wantCode     int
		wantStatus   string
	}{
		{"rejected", 422, "", 400, failed},
		{"authentication failure", 401, "", 502, creating},
		{"rate limited", 429, "", 503, creating},
		{"server error", 500, "", 503, creating},
		{"unexpected status", 204, "", 502, creating},
		{"invalid payment", 200, "{}", 502, creating},
		{"invalid confirmation URL", 200, strings.Replace(samplePayment, "https://example.com/pay", "http://example.com/pay", 1), 502, creating},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.upstreamCode)
				if tc.body != "" {
					_, _ = w.Write([]byte(tc.body))
				}
			}))
			defer upstream.Close()
			store := testStore(t)
			handler := newService(store, &gateway{upstream.URL, "shop", "secret", httpClient()}).routes()

			w := requestPayment(handler, "key", sampleRequest)
			assertPaymentError(t, w, tc.wantCode, http.StatusText(tc.wantCode))
			var body struct {
				UpstreamStatus int `json:"upstream_status"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			wantUpstreamStatus := tc.upstreamCode
			if tc.upstreamCode == http.StatusOK {
				wantUpstreamStatus = 0
			}
			if body.UpstreamStatus != wantUpstreamStatus {
				t.Fatalf("upstream status = %d, want %d", body.UpstreamStatus, wantUpstreamStatus)
			}
			var status string
			var code int
			if err := store.db.QueryRow("SELECT status,error_code FROM payments WHERE idempotency_key='key'").Scan(&status, &code); err != nil || status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("stored status=%q code=%d err=%v", status, code, err)
			}
			if tc.wantStatus == failed {
				w = requestPayment(handler, "key", sampleRequest)
				assertPaymentError(t, w, tc.wantCode, "payment creation rejected")
			} else {
				w = requestPayment(handler, "key", sampleRequest)
				assertPaymentError(t, w, tc.wantCode, http.StatusText(tc.wantCode))
			}
			wantCalls := int32(1)
			if tc.wantStatus == creating {
				wantCalls = 2
			}
			if calls.Load() != wantCalls {
				t.Fatalf("upstream calls = %d, want %d", calls.Load(), wantCalls)
			}
		})
	}
}

func TestCreatePaymentRejectsExistingConflicts(t *testing.T) {
	store := testStore(t)
	handler := newService(store, nil).routes()
	_, raw, err := decodeRequest(strings.NewReader(sampleRequest))
	if err != nil {
		t.Fatal(err)
	}
	if _, claim, err := store.reserve(t.Context(), "key", raw, time.Now().Add(-24*time.Hour)); err != nil || !claim {
		t.Fatalf("reserve: claim=%t err=%v", claim, err)
	}

	w := requestPayment(handler, "key", strings.Replace(sampleRequest, "79.00", "80.00", 1))
	assertPaymentError(t, w, http.StatusConflict, "idempotency key already used for a different request")
	w = requestPayment(handler, "key", sampleRequest)
	assertPaymentError(t, w, http.StatusConflict, "creation result unresolved; do not retry with a new key without reconciliation")
}

func TestCreatePaymentReportsStorageFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"reserve", 0, ""},
		{"save payment", http.StatusOK, samplePayment},
		{"save upstream rejection", http.StatusUnprocessableEntity, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := testStore(t)
			var calls int
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if err := store.db.Close(); err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			wantCalls := 1
			if tc.status == 0 {
				wantCalls = 0
				if err := store.db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			handler := newService(store, &gateway{"https://example.test", "shop", "secret", client}).routes()
			w := requestPayment(handler, "key", sampleRequest)
			assertPaymentError(t, w, http.StatusInternalServerError, "storage error")
			if calls != wantCalls {
				t.Fatalf("upstream calls = %d, want %d", calls, wantCalls)
			}
		})
	}
}

func TestCreatePaymentRejectsInvalidStoredPayment(t *testing.T) {
	store := testStore(t)
	now := time.Now()
	req, raw, err := decodeRequest(strings.NewReader(sampleRequest))
	if err != nil {
		t.Fatal(err)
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
	if _, err := store.db.Exec("UPDATE payments SET payment='{' WHERE idempotency_key='key'"); err != nil {
		t.Fatal(err)
	}
	w := requestPayment(newService(store, nil).routes(), "key", sampleRequest)
	assertPaymentError(t, w, http.StatusInternalServerError, "storage error")
}

func requestPayment(handler http.Handler, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/payments", strings.NewReader(body))
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func assertPaymentError(t *testing.T, w *httptest.ResponseRecorder, code int, message string) {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != code || body.Error != message {
		t.Fatalf("response = %d %s, want %d %q", w.Code, w.Body.String(), code, message)
	}
}
