// main_test.go
package main

import "testing"

func TestRunRejectsInvalidConfiguration(t *testing.T) {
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
}
