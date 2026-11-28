// payment_test.go
package main

import (
	"strings"
	"testing"
	"time"
)

const sampleRequest = `{"amount":"79.00","description":"Purchase","return_url":"https://example.com","callback_url":"http://app:8080/events","metadata":{"a":1,"b":2}}`
const samplePayment = `{"id":"provider-1","status":"pending","paid":false,"amount":{"value":"79.00","currency":"RUB"},"confirmation":{"confirmation_url":"https://example.com/pay"},"extra":123}`
const finalPayment = `{"id":"provider-1","status":"succeeded","paid":true,"amount":{"value":"79.00","currency":"RUB"},"test":true,"extra":123}`

func TestDecodeRequest(t *testing.T) {
	p, a, err := decodeRequest(strings.NewReader(sampleRequest))
	if err != nil || p.Currency != "RUB" {
		t.Fatalf("%+v %v", p, err)
	}
	foreign, _, err := decodeRequest(strings.NewReader(strings.Replace(sampleRequest, `"amount":"79.00"`, `"amount":"79.00","currency":"USD"`, 1)))
	if err != nil || foreign.Currency != "USD" {
		t.Fatalf("currency: %+v %v", foreign, err)
	}
	_, b, err := decodeRequest(strings.NewReader(strings.Replace(sampleRequest, `"a":1,"b":2`, `"b":2,"a":1`, 1)))
	if err != nil || string(a) != string(b) {
		t.Fatal("metadata not canonicalized")
	}
	for _, amount := range []string{"0.00", "-1.00", "1.1", "1e2", "01.00"} {
		if _, _, err := decodeRequest(strings.NewReader(strings.Replace(sampleRequest, "79.00", amount, 1))); err == nil {
			t.Errorf("accepted %s", amount)
		}
	}
	for _, u := range []string{"file:///tmp/a", "http://user:pass@host", "https://", "http://host"} {
		if validURL(u, true) {
			t.Errorf("accepted %s", u)
		}
	}
}
func TestValidatePayment(t *testing.T) {
	p, _, _ := decodeRequest(strings.NewReader(sampleRequest))
	if _, err := validatePayment([]byte(samplePayment), p, "provider-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := validatePayment([]byte(finalPayment), p, "provider-1"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{strings.Replace(finalPayment, "79.00", "80.00", 1), strings.Replace(finalPayment, `"paid":true`, `"paid":false`, 1), strings.Replace(finalPayment, "provider-1", "other", 1)} {
		if _, err := validatePayment([]byte(raw), p, "provider-1"); err == nil {
			t.Fatal("invalid payment accepted")
		}
	}
}
func TestBackoff(t *testing.T) {
	now := time.Now()
	if pollBase(millis(now.Add(-29*time.Minute)), now) != 2*time.Second || pollBase(millis(now.Add(-30*time.Minute)), now) != 30*time.Second {
		t.Fatal("age threshold")
	}
	m := 1
	for i := 0; i < 100; i++ {
		m = nextMultiplier(m)
	}
	if m != 32 || pollDelay(freshInterval, m) != time.Minute || pollDelay(oldInterval, 2) != time.Minute {
		t.Fatal("poll cap")
	}
	if nextCallbackDelay(0) != time.Second || nextCallbackDelay(1) != 2*time.Second || nextCallbackDelay(60) != time.Minute {
		t.Fatal("callback backoff")
	}
}

func TestCancellationDetails(t *testing.T) {
	p, _, _ := decodeRequest(strings.NewReader(sampleRequest))
	raw := `{"id":"provider-1","status":"canceled","amount":{"value":"79.00","currency":"RUB"},"cancellation_details":{"party":"yoo_money","reason":"expired_on_confirmation"}}`
	payment, err := validatePayment([]byte(raw), p, "provider-1")
	if err != nil || payment.CancellationDetails.Party != "yoo_money" || payment.CancellationDetails.Reason != "expired_on_confirmation" {
		t.Fatalf("%+v %v", payment, err)
	}
}
