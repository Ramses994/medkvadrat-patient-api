package ratelimit

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
	_ "modernc.org/sqlite"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return NewStore(db)
}

func TestReserveRelease(t *testing.T) {
	s := testStore(t)
	now := time.Now()
	id, ok, err := s.Reserve(context.Background(), "otp_phone", "7999", time.Minute, 2, now)
	if err != nil || !ok || id <= 0 {
		t.Fatalf("id=%d ok=%v err=%v", id, ok, err)
	}
	id2, ok, err := s.Reserve(context.Background(), "otp_phone", "7999", time.Minute, 2, now)
	if err != nil || !ok || id2 <= 0 || id2 == id {
		t.Fatalf("id2=%d ok=%v err=%v", id2, ok, err)
	}
	_, ok, err = s.Reserve(context.Background(), "otp_phone", "7999", time.Minute, 2, now)
	if err != nil || ok {
		t.Fatalf("want denied, ok=%v err=%v", ok, err)
	}
	if err := s.Release(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	id3, ok, err := s.Reserve(context.Background(), "otp_phone", "7999", time.Minute, 2, now)
	if err != nil || !ok || id3 <= 0 {
		t.Fatalf("after release id=%d ok=%v err=%v", id3, ok, err)
	}
}

func TestReserve_ParallelAtLimit(t *testing.T) {
	s := testStore(t)
	now := time.Now()
	for i := 0; i < 4; i++ {
		if _, ok, err := s.Reserve(context.Background(), "otp_phone", "7999", time.Minute, 5, now); err != nil || !ok {
			t.Fatalf("seed #%d: ok=%v err=%v", i, ok, err)
		}
	}
	var allowed atomic.Int32
	var denied atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, ok, err := s.Reserve(context.Background(), "otp_phone", "7999", time.Minute, 5, now)
			if err != nil {
				t.Errorf("err=%v", err)
				return
			}
			if ok {
				allowed.Add(1)
			} else {
				denied.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if allowed.Load() != 1 || denied.Load() != 1 {
		t.Fatalf("allowed=%d denied=%d", allowed.Load(), denied.Load())
	}
}
