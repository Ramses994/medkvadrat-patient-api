package ratelimit

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Allow increments counters for the given (scope,key) within a rolling fixed window.
// Returns allowed=false when limit exceeded.
func (s *Store) Allow(ctx context.Context, scope string, key string, window time.Duration, limit int, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	windowSec := int(window.Seconds())
	if windowSec <= 0 {
		windowSec = 1
	}

	var count int
	var windowStartUnix int64
	err = tx.QueryRowContext(ctx, `
SELECT count, window_start
FROM rate_limits
WHERE scope=@scope AND rl_key=@key AND window_sec=@ws AND limit_count=@lim`,
		sql.Named("scope", scope),
		sql.Named("key", key),
		sql.Named("ws", windowSec),
		sql.Named("lim", limit),
	).Scan(&count, &windowStartUnix)

	if err != nil && err != sql.ErrNoRows {
		return false, fmt.Errorf("rate select: %w", err)
	}

	nowUnix := now.UTC().Unix()
	if err == sql.ErrNoRows || (nowUnix-windowStartUnix) >= int64(windowSec) {
		count = 0
		windowStartUnix = nowUnix
	}

	if count >= limit {
		return false, nil
	}
	count++

	expiresAtUnix := windowStartUnix + int64(windowSec)
	_, err = tx.ExecContext(ctx, `
INSERT INTO rate_limits(scope, rl_key, window_sec, limit_count, count, window_start, expires_at)
VALUES(@scope, @key, @ws, @lim, @cnt, @start, @exp)
ON CONFLICT(scope, rl_key, window_sec, limit_count) DO UPDATE SET
  count=excluded.count,
  window_start=excluded.window_start,
  expires_at=excluded.expires_at`,
		sql.Named("scope", scope),
		sql.Named("key", key),
		sql.Named("ws", windowSec),
		sql.Named("lim", limit),
		sql.Named("cnt", count),
		sql.Named("start", windowStartUnix),
		sql.Named("exp", expiresAtUnix),
	)
	if err != nil {
		return false, fmt.Errorf("rate upsert: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// Reserve atomically counts active reservations for (scope,key) in the window and,
// if under limit, inserts one row. reservationID identifies that row for Release.
// Concurrent callers serialize via BEGIN IMMEDIATE on a dedicated connection.
func (s *Store) Reserve(ctx context.Context, scope, key string, window time.Duration, limit int, now time.Time) (reservationID int64, allowed bool, err error) {
	if limit <= 0 {
		return 0, false, nil
	}
	windowSec := int(window.Seconds())
	if windowSec <= 0 {
		windowSec = 1
	}
	nowUnix := now.UTC().Unix()
	expiresAt := nowUnix + int64(windowSec)

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, false, err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return 0, false, fmt.Errorf("rate reserve begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()

	if _, err := conn.ExecContext(ctx, `
DELETE FROM rate_limit_reservations
WHERE scope=@scope AND rl_key=@key AND expires_at<=@now`,
		sql.Named("scope", scope),
		sql.Named("key", key),
		sql.Named("now", nowUnix),
	); err != nil {
		return 0, false, fmt.Errorf("rate reserve purge: %w", err)
	}

	var count int
	if err := conn.QueryRowContext(ctx, `
SELECT COUNT(*) FROM rate_limit_reservations
WHERE scope=@scope AND rl_key=@key AND expires_at>@now`,
		sql.Named("scope", scope),
		sql.Named("key", key),
		sql.Named("now", nowUnix),
	).Scan(&count); err != nil {
		return 0, false, fmt.Errorf("rate reserve count: %w", err)
	}
	if count >= limit {
		if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
			return 0, false, err
		}
		committed = true
		return 0, false, nil
	}

	res, err := conn.ExecContext(ctx, `
INSERT INTO rate_limit_reservations(scope, rl_key, created_at, expires_at)
VALUES(@scope, @key, @created, @exp)`,
		sql.Named("scope", scope),
		sql.Named("key", key),
		sql.Named("created", nowUnix),
		sql.Named("exp", expiresAt),
	)
	if err != nil {
		return 0, false, fmt.Errorf("rate reserve insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, false, fmt.Errorf("rate reserve id: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return 0, false, err
	}
	committed = true
	return id, true, nil
}

// Release deletes exactly the reservation row created by Reserve.
func (s *Store) Release(ctx context.Context, reservationID int64) error {
	if reservationID <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM rate_limit_reservations WHERE id=@id`, sql.Named("id", reservationID))
	if err != nil {
		return fmt.Errorf("rate release: %w", err)
	}
	return nil
}
