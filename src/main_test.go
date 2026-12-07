// main_test.go
package main

import "testing"

func TestRunRejectsInvalidConfiguration(t *testing.T) {
	t.Setenv("YOOKASSA_RETURN_URL", "https://example.com/thanks")
	t.Setenv("YOOKASSA_CALLBACK_URL", "http://app/events")
	for _, tc := range []struct{ name, shop, secret, address, want string }{
		{"missing shop", "", "secret", "", "YOOKASSA_SHOP_ID and YOOKASSA_SECRET_KEY are required"},
		{"missing secret", "shop", "", "", "YOOKASSA_SHOP_ID and YOOKASSA_SECRET_KEY are required"},
		{"invalid URL", "shop", "secret", "file:///tmp/payment", "invalid YOOKASSA_API_URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("YOOKASSA_SHOP_ID", tc.shop)
			t.Setenv("YOOKASSA_SECRET_KEY", tc.secret)
			t.Setenv("YOOKASSA_API_URL", tc.address)
			if err := run(); err == nil || err.Error() != tc.want {
				t.Fatalf("run error = %v, want %q", err, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, variable, value, want string }{
		{"missing return URL", "YOOKASSA_RETURN_URL", "", "YOOKASSA_RETURN_URL must be an HTTPS URL"},
		{"invalid return URL", "YOOKASSA_RETURN_URL", "http://example.com", "YOOKASSA_RETURN_URL must be an HTTPS URL"},
		{"missing callback URL", "YOOKASSA_CALLBACK_URL", "", "YOOKASSA_CALLBACK_URL must be an HTTP or HTTPS URL"},
		{"invalid callback URL", "YOOKASSA_CALLBACK_URL", "file:///tmp/events", "YOOKASSA_CALLBACK_URL must be an HTTP or HTTPS URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("YOOKASSA_SHOP_ID", "shop")
			t.Setenv("YOOKASSA_SECRET_KEY", "secret")
			t.Setenv("YOOKASSA_API_URL", "")
			t.Setenv(tc.variable, tc.value)
			if err := run(); err == nil || err.Error() != tc.want {
				t.Fatalf("run error = %v, want %q", err, tc.want)
			}
		})
	}
}
