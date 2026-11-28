package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testStore(t *testing.T) *storage {
	t.Helper()
	s, err := openStorage(filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}
func TestConcurrentReserve(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	_, raw, _ := decodeRequest(strings.NewReader(sampleRequest))
	now := time.Now()
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, claim, err := s.reserve(ctx, "key", raw, now)
			if err != nil {
				t.Error(err)
			}
			if claim {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("winners=%d", winners.Load())
	}
	_, other, _ := decodeRequest(strings.NewReader(strings.Replace(sampleRequest, "79.00", "80.00", 1)))
	if _, _, err := s.reserve(ctx, "key", other, now); !errors.Is(err, errConflict) {
		t.Fatal(err)
	}
}
func TestDurableLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.sqlite")
	s, err := openStorage(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.db.Close() }()
	ctx := context.Background()
	req, raw, _ := decodeRequest(strings.NewReader(sampleRequest))
	now := time.Now()
	r, claim, err := s.reserve(ctx, "key", raw, now)
	if err != nil || !claim {
		t.Fatal(err)
	}
	p, _ := validatePayment([]byte(samplePayment), req, "")
	if err = s.savePayment(ctx, r, []byte(samplePayment), p, now); err != nil {
		t.Fatal(err)
	}
	s.db.Close()
	s, err = openStorage(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err = s.next(ctx, polling)
	if err != nil || string(r.Payment) != samplePayment {
		t.Fatal(err)
	}
	p, _ = validatePayment([]byte(finalPayment), req, "provider-1")
	if err = s.savePayment(ctx, r, []byte(finalPayment), p, now); err != nil {
		t.Fatal(err)
	}
	r, err = s.next(ctx, delivering)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.postpone(ctx, r, now.Add(time.Second), 1); err != nil {
		t.Fatal(err)
	}
	if err = s.delivered(ctx, r, now); err != nil {
		t.Fatal(err)
	}
	r, claim, err = s.reserve(ctx, "key", raw, now)
	if err != nil || claim || r.Status != completed || r.DeliveredAt == 0 {
		t.Fatalf("%+v %v", r, err)
	}
}
func TestUncertainCreation(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	_, raw, _ := decodeRequest(strings.NewReader(sampleRequest))
	now := time.Now()
	r, claim, err := s.reserve(ctx, "key", raw, now)
	if err != nil || !claim {
		t.Fatal(err)
	}
	if err = s.creationFailure(ctx, r, 503, false, now); err != nil {
		t.Fatal(err)
	}
	r2, claim, err := s.reserve(ctx, "key", raw, now.Add(time.Second))
	if err != nil || !claim || r2.ID != r.ID {
		t.Fatal("retry did not reuse record", err)
	}
	r2, claim, err = s.reserve(ctx, "key", raw, now.Add(24*time.Hour))
	if err != nil || claim || r2.Status != unresolved {
		t.Fatal("unsafe retry", err)
	}
}
