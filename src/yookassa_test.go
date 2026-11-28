// yookassa_test.go
package main

import (
	"context"
	"encoding/json"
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
	for _, call := range []func() ([]byte, error){func() ([]byte, error) { return g.create(context.Background(), p, "key") }, func() ([]byte, error) { return g.get(context.Background(), "provider-1") }} {
		raw, err := call()
		if err != nil || string(raw) != samplePayment {
			t.Fatalf("%s %v", raw, err)
		}
	}
}
