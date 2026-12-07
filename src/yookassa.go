// yookassa.go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultAPI = "https://api.yookassa.ru/v3"
const maxResponseBytes = 2 << 20

type upstreamError struct {
	Status int
	Cause  error
}

func (e *upstreamError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("YooKassa HTTP %d", e.Status)
	}
	if errors.Is(e.Cause, context.DeadlineExceeded) {
		return "YooKassa timeout"
	}
	return "YooKassa request failed"
}
func (e *upstreamError) Unwrap() error { return e.Cause }

type gateway struct {
	base, shop, secret string
	client             *http.Client
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (g *gateway) create(ctx context.Context, p paymentRequest, key, returnURL string) ([]byte, error) {
	body := struct {
		Amount struct {
			Value    string `json:"value"`
			Currency string `json:"currency"`
		} `json:"amount"`
		Capture      bool `json:"capture"`
		Confirmation struct {
			Type      string `json:"type"`
			ReturnURL string `json:"return_url"`
		} `json:"confirmation"`
		Description string            `json:"description"`
		Metadata    map[string]string `json:"metadata"`
	}{Capture: true, Description: p.Description}
	body.Amount.Value = p.Amount
	body.Amount.Currency = p.Currency
	body.Confirmation.Type = "redirect"
	body.Confirmation.ReturnURL = returnURL
	body.Metadata = map[string]string{"idempotency_key": key}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return g.call(ctx, http.MethodPost, "/payments", key, raw)
}
func (g *gateway) get(ctx context.Context, id string) ([]byte, error) {
	return g.call(ctx, http.MethodGet, "/payments/"+url.PathEscape(id), "", nil)
}
func (g *gateway) call(ctx context.Context, method, path, key string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(g.base, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(g.shop, g.secret)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotence-Key", key)
	}
	res, err := g.client.Do(req)
	if err != nil {
		return nil, &upstreamError{Cause: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, &upstreamError{Status: res.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return nil, &upstreamError{Cause: err}
	}
	if len(raw) > maxResponseBytes {
		return nil, errors.New("YooKassa response too large")
	}
	return raw, nil
}

func creationError(err error) (code int, permanent bool) {
	var e *upstreamError
	if errors.As(err, &e) {
		switch e.Status {
		case 400, 422:
			return http.StatusBadRequest, true
		case 401, 403, 404:
			return http.StatusBadGateway, false
		case 429, 503:
			return http.StatusServiceUnavailable, false
		}
		if errors.Is(e.Cause, context.DeadlineExceeded) {
			return http.StatusGatewayTimeout, false
		}
		if e.Status >= 500 || e.Status == 0 {
			return http.StatusServiceUnavailable, false
		}
	}
	return http.StatusBadGateway, false
}
