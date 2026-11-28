// server_test.go
package main

import (
	"context"
	"encoding/json"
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
		if cbCalls.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(204)
	}))
	defer callback.Close()
	s := newService(testStore(t), &gateway{upstream.URL, "shop", "secret", httpClient()})
	raw := strings.Replace(sampleRequest, "http://app:8080/events", callback.URL, 1)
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
