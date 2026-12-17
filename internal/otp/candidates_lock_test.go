package otp

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
	_ "modernc.org/sqlite"
)

func TestRewriteLockedCandidates_VersionConflict(t *testing.T) {
	db, err := sql.Open("sqlite", "file:otp_lock_version?mode=memory&cache=shared&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal("class=sqlite")
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(4)
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal("class=migrate")
	}
	repo := NewRepo(db)
	ctx := context.Background()
	const rid = "req-lock"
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
		ExcludedIDs:    []int64{22},
	}); err != nil {
		t.Fatal("class=lock")
	}
	if err := repo.MarkVerified(ctx, rid, time.Now()); err != nil {
		t.Fatal("class=verify_mark")
	}
	row, err := repo.Get(ctx, rid)
	if err != nil || row.AccessScope != AccessScopeFamily || row.RecipientCount != 1 || row.CandidatesVersion != 0 {
		t.Fatalf("class=snapshot scope_ok=%t count=%d ver=%d err=%t", row.AccessScope == AccessScopeFamily, row.RecipientCount, row.CandidatesVersion, err != nil)
	}
	base, err := ParsePatientIDs(row.BaselinePatientIDs)
	excl, err2 := ParsePatientIDs(row.ExcludedPatientIDs)
	if err != nil || err2 != nil || len(base) != 1 || base[0] != 11 || len(excl) != 1 || excl[0] != 22 {
		t.Fatal("class=id_json")
	}
	if !stringsHasPrefix(row.RecipientKey, "max:") {
		t.Fatal("class=recipient_key")
	}

	expandedA := `[{"code_hash":"h","user_id":7,"candidates":[{"patient_id":11},{"patient_id":33}]}]`
	expandedB := `[{"code_hash":"h","user_id":7,"candidates":[{"patient_id":11},{"patient_id":44}]}]`
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	okN, failN := 0, 0
	wg.Add(2)
	for _, payload := range []string{expandedA, expandedB} {
		payload := payload
		go func() {
			defer wg.Done()
			<-start
			err := repo.RewriteLockedCandidates(ctx, rid, payload, row.RecipientKey, 0)
			mu.Lock()
			if err == nil {
				okN++
			} else {
				failN++
			}
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if okN != 1 || failN != 1 {
		t.Fatalf("class=race ok=%d fail=%d", okN, failN)
	}
	after, err := repo.Get(ctx, rid)
	if err != nil || after.CandidatesVersion != 1 || after.AccessScope != AccessScopeFamily {
		t.Fatalf("class=version ver=%d err=%t", after.CandidatesVersion, err != nil)
	}
	if err := repo.RewriteLockedCandidates(ctx, rid, expandedA, "max:999", after.CandidatesVersion); err == nil {
		t.Fatal("class=key_mismatch")
	}
	if err := repo.RewriteLockedCandidates(ctx, rid, expandedA, after.RecipientKey, 0); err == nil {
		t.Fatal("class=stale_version")
	}
	stale, err := repo.Get(ctx, rid)
	if err != nil || stale.CandidatesVersion != 1 {
		t.Fatalf("class=version_held ver=%d err=%t", stale.CandidatesVersion, err != nil)
	}

	if _, err := db.ExecContext(ctx, `UPDATE otp_requests SET access_scope = ? WHERE request_id = ?`, AccessScopeDirect, rid); err != nil {
		t.Fatal("class=scope_flip")
	}
	if err := repo.RewriteLockedCandidates(ctx, rid, expandedA, stale.RecipientKey, 1); err == nil {
		t.Fatal("class=direct_rewrite")
	}
	held, err := repo.Get(ctx, rid)
	if err != nil || held.AccessScope != AccessScopeDirect || held.CandidatesVersion != 1 {
		t.Fatalf("class=direct_held ver=%d err=%t", held.CandidatesVersion, err != nil)
	}
}

func stringsHasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}
