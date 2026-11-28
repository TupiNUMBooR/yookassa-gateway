package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	creating   = "creating"
	polling    = "polling"
	delivering = "delivering"
	completed  = "completed"
	failed     = "failed"
	unresolved = "unresolved"
)

var (
	amountPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})\.[0-9]{2}$`)
	keyPattern    = regexp.MustCompile(`^[\x21-\x7e]{1,64}$`)
	idPattern     = regexp.MustCompile(`^[a-zA-Z0-9-]{1,128}$`)
)

type paymentRequest struct {
	Amount      string          `json:"amount"`
	Currency    string          `json:"currency"`
	Description string          `json:"description"`
	ReturnURL   string          `json:"return_url"`
	CallbackURL string          `json:"callback_url"`
	Metadata    json.RawMessage `json:"metadata,omitempty"`
}

type record struct {
	ID            string
	Key           string
	Request       json.RawMessage
	Payment       json.RawMessage
	Status        string
	NextAttempt   int64
	CreatedAt     int64
	UpdatedAt     int64
	CompletedAt   int64
	DeliveredAt   int64
	CallbackDelay int64
	ErrorCode     int
}

type paymentInfo struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Paid   bool   `json:"paid"`
	Amount struct {
		Value    string `json:"value"`
		Currency string `json:"currency"`
	} `json:"amount"`
	Confirmation struct {
		URL string `json:"confirmation_url"`
	} `json:"confirmation"`
}

func decodeRequest(r io.Reader) (paymentRequest, []byte, error) {
	var p paymentRequest
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return p, nil, errors.New("invalid JSON request")
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return p, nil, errors.New("expected one JSON object")
	}
	if !amountPattern.MatchString(p.Amount) || p.Amount == "0.00" {
		return p, nil, errors.New("amount must be a positive decimal string with two decimal places")
	}
	if p.Currency == "" {
		p.Currency = "RUB"
	}
	if p.Currency != "RUB" {
		return p, nil, errors.New("currency must be RUB")
	}
	if strings.TrimSpace(p.Description) == "" || utf8.RuneCountInString(p.Description) > 128 {
		return p, nil, errors.New("description must contain 1 to 128 characters")
	}
	if !validURL(p.ReturnURL, true) {
		return p, nil, errors.New("return_url must be an HTTPS URL")
	}
	if !validURL(p.CallbackURL, false) {
		return p, nil, errors.New("callback_url must be an HTTP or HTTPS URL")
	}
	if len(p.Metadata) > 0 {
		// Normalize object key order and whitespace without rounding numbers.
		var meta any
		md := json.NewDecoder(bytes.NewReader(p.Metadata))
		md.UseNumber()
		if err := md.Decode(&meta); err != nil {
			return p, nil, errors.New("invalid metadata")
		}
		p.Metadata, _ = json.Marshal(meta)
	}
	raw, err := json.Marshal(p)
	return p, raw, err
}

func validURL(s string, httpsOnly bool) bool {
	u, err := url.Parse(s)
	return err == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "https" || (!httpsOnly && u.Scheme == "http")) && !strings.ContainsAny(s, "\r\n\t ")
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func validatePayment(raw []byte, req paymentRequest, expectedID string) (paymentInfo, error) {
	var p paymentInfo
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, errors.New("invalid YooKassa JSON")
	}
	if !idPattern.MatchString(p.ID) || (expectedID != "" && p.ID != expectedID) {
		return p, errors.New("unexpected payment ID")
	}
	if p.Amount.Value != req.Amount || p.Amount.Currency != req.Currency {
		return p, errors.New("unexpected payment amount or currency")
	}
	switch p.Status {
	case "pending", "waiting_for_capture", "canceled":
	case "succeeded":
		if !p.Paid {
			return p, errors.New("succeeded payment is not marked paid")
		}
	default:
		return p, errors.New("unknown payment status")
	}
	return p, nil
}

func terminal(p paymentInfo) bool { return p.Status == "succeeded" || p.Status == "canceled" }
