package main

import (
	"testing"
	"time"
)

func TestPollBase(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	for _, tc := range []struct{ age, want time.Duration }{
		{0, 2 * time.Second},
		{2*time.Minute - time.Millisecond, 2 * time.Second},
		{2 * time.Minute, 5 * time.Second},
		{10*time.Minute - time.Millisecond, 5 * time.Second},
		{10 * time.Minute, 15 * time.Second},
		{30*time.Minute - time.Millisecond, 15 * time.Second},
		{30 * time.Minute, 30 * time.Second},
		{2*time.Hour - time.Millisecond, 30 * time.Second},
		{2 * time.Hour, time.Minute},
	} {
		if got := pollBase(now.Add(-tc.age).UnixMilli(), now); got != tc.want {
			t.Errorf("age=%s: got %s, want %s", tc.age, got, tc.want)
		}
	}
}
