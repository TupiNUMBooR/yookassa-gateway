// storage.go
package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS payments (
 idempotency_key TEXT NOT NULL PRIMARY KEY,
 request TEXT NOT NULL,
 payment TEXT,
 status TEXT NOT NULL CHECK(status IN ('creating','polling','delivering','completed','failed','unresolved')),
 next_attempt_at INTEGER,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 completed_at INTEGER,
 delivered_at INTEGER,
 callback_delay INTEGER NOT NULL DEFAULT 0,
 error_code INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_polling ON payments(next_attempt_at) WHERE status='polling';
CREATE INDEX IF NOT EXISTS idx_delivering ON payments(next_attempt_at) WHERE status='delivering';
CREATE INDEX IF NOT EXISTS idx_creating ON payments(created_at) WHERE status='creating';
`
const fields = `idempotency_key,request,COALESCE(payment,''),status,COALESCE(next_attempt_at,0),created_at,updated_at,COALESCE(completed_at,0),COALESCE(delivered_at,0),callback_delay,error_code`

// Reserve the key before sending the first upstream request. A short lease
// permits an explicit client retry after a crash or an uncertain response.
const createLease = 45 * time.Second

// Leave a margin before YooKassa's 24-hour idempotency window expires.
const createWindow = 23*time.Hour + 58*time.Minute

var errConflict = errors.New("idempotency key already used for a different request")

type storage struct{ db *sql.DB }

func openStorage(path string) (*storage, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err = initSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	return &storage{db}, nil
}

// Upgrade the original schema without dropping payment history.
func initSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var legacy int
	if err = tx.QueryRow(`SELECT count(*) FROM pragma_table_info('payments') WHERE name='id'`).Scan(&legacy); err != nil {
		return err
	}
	if legacy != 0 {
		if _, err = tx.Exec(`ALTER TABLE payments RENAME TO payments_legacy`); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(schema); err != nil {
		return err
	}
	if legacy != 0 {
		const columns = `idempotency_key,request,payment,status,next_attempt_at,created_at,updated_at,completed_at,delivered_at,callback_delay,error_code`
		if _, err = tx.Exec(`INSERT INTO payments (` + columns + `) SELECT ` + columns + ` FROM payments_legacy`); err != nil {
			return err
		}
		if _, err = tx.Exec(`DROP TABLE payments_legacy`); err != nil {
			return err
		}
		// The old table owned the original index names.
		if _, err = tx.Exec(schema); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Observe an existing attempt without claiming or retrying it.
func (s *storage) waitCreation(ctx context.Context, initial record) (record, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		r, err := scanRecord(s.db.QueryRowContext(ctx, `SELECT `+fields+` FROM payments WHERE idempotency_key=?`, initial.Key))
		if err != nil {
			return r, err
		}
		if r.Status != creating || r.NextAttempt != initial.NextAttempt {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-ticker.C:
		}
	}
}

type scanner interface{ Scan(...any) error }

func scanRecord(s scanner) (record, error) {
	var r record
	var req, pay string
	err := s.Scan(&r.Key, &req, &pay, &r.Status, &r.NextAttempt, &r.CreatedAt, &r.UpdatedAt, &r.CompletedAt, &r.DeliveredAt, &r.CallbackDelay, &r.ErrorCode)
	r.Request = []byte(req)
	if pay != "" {
		r.Payment = []byte(pay)
	}
	return r, err
}
func millis(t time.Time) int64 { return t.UnixMilli() }

// The INSERT and retry claim run in one transaction. Only its winner can call
// YooKassa. Existing confirmed payments never trigger another POST.
func (s *storage) reserve(ctx context.Context, key string, raw []byte, now time.Time) (record, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return record{}, false, err
	}
	defer tx.Rollback()
	n := millis(now)
	lease := millis(now.Add(createLease))
	result, err := tx.ExecContext(ctx, `INSERT INTO payments(idempotency_key,request,status,next_attempt_at,created_at,updated_at) VALUES(?,?,'creating',?,?,?) ON CONFLICT(idempotency_key) DO NOTHING`, key, string(raw), lease, n, n)
	if err != nil {
		return record{}, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return record{}, false, err
	}
	r, err := scanRecord(tx.QueryRowContext(ctx, `SELECT `+fields+` FROM payments WHERE idempotency_key=?`, key))
	if err != nil {
		return r, false, err
	}
	if !bytes.Equal(r.Request, raw) {
		return r, false, errConflict
	}
	claim := inserted == 1
	if !claim && r.Status == creating && r.NextAttempt <= n {
		if now.Sub(time.UnixMilli(r.CreatedAt)) >= createWindow {
			_, err = tx.ExecContext(ctx, `UPDATE payments SET status='unresolved',next_attempt_at=NULL,updated_at=? WHERE idempotency_key=?`, n, r.Key)
			r.Status = unresolved
			r.NextAttempt = 0
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE payments SET next_attempt_at=?,updated_at=? WHERE idempotency_key=?`, lease, n, r.Key)
			r.NextAttempt = lease
			claim = true
		}
		if err != nil {
			return r, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return r, false, err
	}
	return r, claim, nil
}

func (s *storage) creationFailure(ctx context.Context, r record, code int, permanent bool, now time.Time) error {
	status := creating
	var next any = millis(now)
	if permanent {
		status = failed
		next = nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE payments SET status=?,next_attempt_at=?,updated_at=?,error_code=? WHERE idempotency_key=? AND status='creating' AND next_attempt_at=?`, status, next, millis(now), code, r.Key, r.NextAttempt)
	return err
}

func (s *storage) savePayment(ctx context.Context, r record, raw []byte, p paymentInfo, now time.Time) error {
	status := polling
	next := millis(now.Add(pollBase(r.CreatedAt, now)))
	if r.Status == creating {
		next = millis(now)
	}
	var done any
	if terminal(p) {
		status = delivering
		next = millis(now)
		done = millis(now)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE payments SET payment=?,status=?,next_attempt_at=?,updated_at=?,completed_at=?,error_code=0 WHERE idempotency_key=? AND status=? AND next_attempt_at=?`, string(raw), status, next, millis(now), done, r.Key, r.Status, r.NextAttempt)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("payment state changed before save")
	}
	return nil
}

func (s *storage) next(ctx context.Context, status string) (record, error) {
	// Literal predicates allow SQLite to use the corresponding partial index.
	query := `SELECT ` + fields + ` FROM payments WHERE status='polling' ORDER BY next_attempt_at LIMIT 1`
	if status == delivering {
		query = `SELECT ` + fields + ` FROM payments WHERE status='delivering' ORDER BY next_attempt_at LIMIT 1`
	}
	return scanRecord(s.db.QueryRowContext(ctx, query))
}
func (s *storage) postpone(ctx context.Context, r record, next time.Time, callbackDelay int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE payments SET next_attempt_at=?,updated_at=?,callback_delay=? WHERE idempotency_key=? AND status=?`, millis(next), millis(time.Now()), callbackDelay, r.Key, r.Status)
	return err
}
func (s *storage) delivered(ctx context.Context, r record, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE payments SET status='completed',next_attempt_at=NULL,updated_at=?,delivered_at=?,callback_delay=0 WHERE idempotency_key=? AND status='delivering'`, millis(now), millis(now), r.Key)
	return err
}
func (s *storage) expireCreating(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE payments SET status='unresolved',next_attempt_at=NULL,updated_at=? WHERE status='creating' AND created_at<=? AND next_attempt_at<=?`, millis(now), millis(now.Add(-createWindow)), millis(now))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
