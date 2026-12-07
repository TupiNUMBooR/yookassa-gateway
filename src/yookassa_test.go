// yookassa_test.go
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGateway(t *testing.T) {
	p, _, _ := decodeRequest(strings.NewReader(sampleRequest))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, pw, ok := r.BasicAuth()
		if !ok || u != "shop" || pw != "secret" {
			t.Error("bad auth")
		}
		switch r.Method {
		case "POST":
			if r.URL.Path != "/v3/payments" || r.Header.Get("Idempotence-Key") != "key" {
				t.Error("bad create request")
			}
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			confirmation, ok := b["confirmation"].(map[string]any)
			if !ok || confirmation["return_url"] != "https://example.com" {
				t.Errorf("unexpected return URL: %v", b["confirmation"])
			}
			metadata, ok := b["metadata"].(map[string]any)
			if b["capture"] != true || !ok || len(metadata) != 1 || metadata["idempotency_key"] != "key" {
				t.Error("bad create body")
			}
		case "GET":
			if r.URL.Path != "/v3/payments/provider-1" {
				t.Error("bad polling path")
			}
		default:
			t.Error("bad method")
		}
		_, _ = w.Write([]byte(samplePayment))
	}))
	defer upstream.Close()
	g := gateway{upstream.URL + "/v3", "shop", "secret", httpClient()}
	for _, call := range []func() ([]byte, error){func() ([]byte, error) { return g.create(context.Background(), p, "key", "https://example.com") }, func() ([]byte, error) { return g.get(context.Background(), "provider-1") }} {
		raw, err := call()
		if err != nil || string(raw) != samplePayment {
			t.Fatalf("%s %v", raw, err)
		}
	}
}

func TestGatewayRejectsRedirectAndOversizedResponse(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"redirect", "YooKassa HTTP 302"},
		{"oversized", "YooKassa response too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/payments/provider-1" {
					t.Errorf("unexpected request to %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.name == "redirect" {
					http.Redirect(w, r, "/redirected", http.StatusFound)
					return
				}
				_, _ = io.WriteString(w, strings.Repeat("x", maxResponseBytes+1))
			}))
			defer upstream.Close()
			g := gateway{upstream.URL, "shop", "secret", httpClient()}
			if _, err := g.get(t.Context(), "provider-1"); err == nil || err.Error() != tc.want {
				t.Fatalf("gateway error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestGatewayClassifiesTransportErrors(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		cause         error
		code          int
	}{
		{"timeout", "YooKassa timeout", context.DeadlineExceeded, http.StatusGatewayTimeout},
		{"connection failure", "YooKassa request failed", io.ErrUnexpectedEOF, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, tc.cause
			})}
			g := gateway{"https://example.test", "shop", "secret", client}
			_, err := g.get(t.Context(), "provider-1")
			if !errors.Is(err, tc.cause) || err.Error() != tc.message {
				t.Fatalf("gateway error = %v, want %q wrapping %v", err, tc.message, tc.cause)
			}
			if code, permanent := creationError(err); code != tc.code || permanent {
				t.Fatalf("creation error = %d, permanent=%t, want %d and retryable", code, permanent, tc.code)
			}
		})
	}
}

func TestGatewayRejectsTruncatedResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "{}")
	}))
	defer upstream.Close()
	g := gateway{upstream.URL, "shop", "secret", httpClient()}
	if _, err := g.get(t.Context(), "provider-1"); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("gateway error = %v, want io.ErrUnexpectedEOF", err)
	}
}
