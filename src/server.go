package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const maxRequestBytes = 64 << 10

type creationResponse struct {
	ID         string `json:"id"`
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
	return mux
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
		logf("[ERROR] Reserve payment: %v", err)
		writeError(w, 500, "storage error")
		return
	}
	if !claim {
		switch r.Status {
		case creating:
			w.Header().Set("Retry-After", "2")
			writeJSON(w, 202, creationResponse{ID: r.ID, Status: creating})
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
				logf("[ERROR] Read payment: id=%s: %v", r.ID, err)
				writeError(w, 500, "storage error")
				return
			}
			writeJSON(w, 200, creationResponse{r.ID, p.ID, p.Confirmation.URL, p.Status})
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
		logf("[ERROR] Creation failed: id=%s: %v", r.ID, err)
		if saveErr := s.store.creationFailure(ctx, r, code, permanent, time.Now()); saveErr != nil {
			logf("[ERROR] Save creation failure: id=%s: %v", r.ID, saveErr)
			writeError(w, 500, "storage error")
			return
		}
		body := map[string]any{"id": r.ID, "error": http.StatusText(code)}
		var upstream *upstreamError
		if errors.As(err, &upstream) && upstream.Status != 0 {
			body["upstream_status"] = upstream.Status
		}
		writeJSON(w, code, body)
		return
	}
	if err = s.store.savePayment(ctx, r, response, p, time.Now()); err != nil {
		logf("[ERROR] Save payment: id=%s: %v", r.ID, err)
		writeError(w, 500, "storage error")
		return
	}
	logf("Payment created: id=%s amount=%s %s", r.ID, req.Amount, req.Currency)
	if terminal(p) {
		logPaymentStatus(r.ID, p)
	}
	s.wakeWorkers()
	writeJSON(w, 201, creationResponse{r.ID, p.ID, p.Confirmation.URL, p.Status})
}
