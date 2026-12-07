// server.go
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/tupinumboor/go-http-log"
	"github.com/tupinumboor/go-logger"
)

const maxRequestBytes = 64 << 10

type creationResponse struct {
	PaymentID  string `json:"payment_id,omitempty"`
	PaymentURL string `json:"payment_url,omitempty"`
	Status     string `json:"status"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func (s *service) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /payments", s.createPayment)
	return httplog.Handler(mux)
}
func (s *service) createPayment(w http.ResponseWriter, h *http.Request) {
	key := h.Header.Get("Idempotency-Key")
	if !keyPattern.MatchString(key) {
		writeError(w, 400, "Idempotency-Key must contain 1 to 64 visible ASCII characters")
		return
	}
	h.Body = http.MaxBytesReader(w, h.Body, maxRequestBytes)
	req, raw, err := decodeRequest(h.Body)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	// Once reserved, finish saving the result even if the client disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.Context()), 40*time.Second)
	defer cancel()
	r, claim, err := s.store.reserve(ctx, key, raw, time.Now())
	if errors.Is(err, errConflict) {
		writeError(w, 409, err.Error())
		return
	}
	if err != nil {
		logger.Error("Reserve payment: %v", err)
		writeError(w, 500, "storage error")
		return
	}
	if !claim {
		if r.Status == creating {
			r, err = s.store.waitCreation(ctx, r)
			if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				writeError(w, 504, "payment creation timeout")
				return
			}
			if err != nil {
				logger.Error("Wait creation: %v", err)
				writeError(w, 500, "storage error")
				return
			}
		}
		switch r.Status {
		case creating:
			code := r.ErrorCode
			if code < 500 {
				code = 502
			}
			writeError(w, code, "payment creation failed; retry with the same key")
		case failed:
			code := r.ErrorCode
			if code < 400 {
				code = 400
			}
			writeError(w, code, "payment creation rejected")
		case unresolved:
			writeError(w, 409, "creation result unresolved; do not retry with a new key without reconciliation")
		default:
			var p paymentInfo
			if err = json.Unmarshal(r.Payment, &p); err != nil {
				logger.Error("Read payment: key=%s: %v", r.Key, err)
				writeError(w, 500, "storage error")
				return
			}
			writeJSON(w, 200, creationResponse{p.ID, p.Confirmation.URL, p.Status})
		}
		return
	}
	// Never make multiple upstream attempts in a single incoming request.
	upstreamCtx, stop := context.WithTimeout(ctx, 30*time.Second)
	response, err := s.gateway.create(upstreamCtx, req, key)
	stop()
	var p paymentInfo
	if err == nil {
		p, err = validatePayment(response, req, "")
	}
	if err == nil && p.Status == "pending" && !validURL(p.Confirmation.URL, true) {
		err = errors.New("missing or invalid payment confirmation URL")
	}
	if err != nil {
		code, permanent := creationError(err)
		logger.Error("Creation failed: key=%s: %v", r.Key, err)
		if saveErr := s.store.creationFailure(ctx, r, code, permanent, time.Now()); saveErr != nil {
			logger.Error("Save creation failure: key=%s: %v", r.Key, saveErr)
			writeError(w, 500, "storage error")
			return
		}
		body := map[string]any{"error": http.StatusText(code)}
		var upstream *upstreamError
		if errors.As(err, &upstream) && upstream.Status != 0 {
			body["upstream_status"] = upstream.Status
		}
		writeJSON(w, code, body)
		return
	}
	if err = s.store.savePayment(ctx, r, response, p, time.Now()); err != nil {
		logger.Error("Save payment: key=%s: %v", r.Key, err)
		writeError(w, 500, "storage error")
		return
	}
	logger.Info("Payment created: key=%s amount=%s %s", r.Key, req.Amount, req.Currency)
	if terminal(p) {
		logPaymentStatus(r.Key, p)
	}
	s.wakeWorkers()
	writeJSON(w, 201, creationResponse{p.ID, p.Confirmation.URL, p.Status})
}
