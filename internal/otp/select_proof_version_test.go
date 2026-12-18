package otp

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

func TestSelectProofAndConsume_VersionCAS(t *testing.T) {
	db := openOTPLockDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	const rid = "req-proof-ver"
	seedVerifiedFamily(t, repo, rid)

	exp := time.Now().Add(time.Minute)
	if err := repo.SetSelectProof(ctx, rid, "proof-a", exp, 0); err != nil {
		t.Fatal("class=proof_set")
	}
	if err := repo.SetSelectProof(ctx, rid, "proof-b", exp, 1); err == nil {
		t.Fatal("class=stale_proof_accepted")
	}
	expanded := `[{"code_hash":"h","user_id":7,"candidates":[{"patient_id":11},{"patient_id":33}]}]`
	if err := repo.RewriteLockedCandidates(ctx, rid, expanded, MaxRecipientKey(7), 0); err != nil {
		t.Fatal("class=bump")
	}
	bumped, err := repo.Get(ctx, rid)
	if err != nil || bumped.CandidatesVersion != 1 || bumped.SelectProofHash != "" {
		t.Fatalf("class=proof_cleared ver=%d hash_empty=%t err=%t", bumped.CandidatesVersion, bumped.SelectProofHash == "", err != nil)
	}
	if err := repo.Consume(ctx, db, rid, 11, time.Now(), "proof-a", 0); err == nil {
		t.Fatal("class=stale_consume")
	}
	if err := repo.SetSelectProof(ctx, rid, "proof-c", exp, 1); err != nil {
		t.Fatal("class=proof_new_ver")
	}
	if err := repo.Consume(ctx, db, rid, 11, time.Now(), "proof-c", 0); err == nil {
		t.Fatal("class=consume_old_ver")
	}
	if err := repo.Consume(ctx, db, rid, 11, time.Now(), "proof-c", 1); err != nil {
		t.Fatal("class=consume_match")
	}
}

func TestSelectProofAndConsume_VersionBumpRace(t *testing.T) {
	db := openOTPLockDB(t)
	repo := NewRepo(db)
	ctx := context.Background()
	const rounds = 24
	var both int
	for i := 0; i < rounds; i++ {
		rid := "req-proof-race-" + itoa(i)
		seedVerifiedFamily(t, repo, rid)
		expanded := `[{"code_hash":"h","user_id":7,"candidates":[{"patient_id":11},{"patient_id":44}]}]`
		start := make(chan struct{})
		var wg sync.WaitGroup
		var consumeOK, bumpOK atomic.Int32
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			exp := time.Now().Add(time.Minute)
			if err := repo.SetSelectProof(ctx, rid, "proof-race", exp, 0); err != nil {
				return
			}
			if err := repo.Consume(ctx, db, rid, 11, time.Now(), "proof-race", 0); err == nil {
				consumeOK.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := repo.RewriteLockedCandidates(ctx, rid, expanded, MaxRecipientKey(7), 0); err == nil {
				bumpOK.Add(1)
			}
		}()
		close(start)
		wg.Wait()
		if consumeOK.Load() > 0 && bumpOK.Load() > 0 {
			both++
		}
		if consumeOK.Load() == 0 && bumpOK.Load() == 0 {
			t.Fatalf("class=stall round=%d", i)
		}
	}
	if both != 0 {
		t.Fatalf("class=both_succeeded rounds=%d", both)
	}
}

func openOTPLockDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal("class=sqlite")
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(4)
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal("class=migrate")
	}
	return db
}

func seedVerifiedFamily(t *testing.T, repo *Repo, rid string) {
	t.Helper()
	ctx := context.Background()
	if err := repo.Create(ctx, RequestRow{
		RequestID:      rid,
		Phone:          "70000000011",
		CodeHash:       `["h"]`,
		CandidatesJSON: `[{"code_hash":"h","candidates":[{"patient_id":11}]}]`,
		ExpiresAt:      time.Now().Add(time.Hour),
		Format:         FormatAddresses,
		IssuedMode:     "prod",
		IssuedDelivery: "max",
	}); err != nil {
		t.Fatal("class=create")
	}
	locked := `[{"code_hash":"h","user_id":7,"candidates":[{"patient_id":11}]}]`
	if err := repo.SetCandidates(ctx, rid, DeliveryLock{
		CodeHash:       `["h"]`,
		CandidatesJSON: locked,
		AccessScope:    AccessScopeFamily,
		RecipientKey:   MaxRecipientKey(7),
		RecipientCount: 1,
		BaselineIDs:    []int64{11},
	}); err != nil {
		t.Fatal("class=lock")
	}
	if err := repo.MarkVerified(ctx, rid, time.Now()); err != nil {
		t.Fatal("class=verify_mark")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
