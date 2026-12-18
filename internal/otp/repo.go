package otp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type RequestRow struct {
	RequestID            string
	Phone                string
	CodeHash             string
	CandidatesJSON       string
	Attempts             int
	ExpiresAt            time.Time
	VerifiedAt           sql.NullTime
	SelectedPatient      sql.NullInt64
	Whitelisted          bool
	UsedAt               sql.NullTime
	CreatedAt            time.Time
	Format               int
	IssuedMode           string
	IssuedDelivery       string // pilot | email | max | none — opaque pilot rows die when SMTP is enabled
	SelectProofHash      string
	SelectProofExpiresAt sql.NullTime
	AccessScope          string // family | direct | empty (legacy / not yet locked)
	RecipientKey         string // opaque max:<id> or mail:<hmac16>; never a mailbox
	RecipientCount       int
	BaselinePatientIDs   string // JSON int64[] locked at delivery
	ExcludedPatientIDs   string // JSON int64[] adults withheld from family expand
	CandidatesVersion    int
}

// FormatAddresses marks a row that stores one code per mailbox. Rows written before it have format 0.
const FormatAddresses = 2

var ErrOldFormat = errors.New("otp request has the old format")

// AddressGroup is one mailbox or one MAX user: its code hash and the profiles that share it.
// UserID is set for MAX (opaque messenger id). Email groups leave it empty so the mailbox is not stored.
// RecipientKey is that group's opaque id (max:<id> or mail:<hmac>). LockAddress copies it onto the row.
type AddressGroup struct {
	CodeHash     string           `json:"code_hash"`
	Candidates   []CandidatesItem `json:"candidates"`
	UserID       int64            `json:"user_id,omitempty"`
	RecipientKey string           `json:"recipient_key,omitempty"`
}

var ErrConsumed = errors.New("otp request already used")

type CandidatesItem struct {
	PatientID  int64  `json:"patient_id"`
	FullName   string `json:"full_name,omitempty"`   // legacy decode only; new rows omit this
	LastName   string `json:"last_name,omitempty"`   // server-side only
	FirstName  string `json:"first_name,omitempty"`  // server-side only
	MiddleName string `json:"middle_name,omitempty"` // server-side only
}

type Repo struct {
	db *sql.DB
}

func NewRepo(db *sql.DB) *Repo { return &Repo{db: db} }

func (r *Repo) Create(ctx context.Context, row RequestRow) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO otp_requests(request_id, phone, code_hash, candidates, attempts, expires_at, verified_at, selected_patient, whitelisted, format, issued_mode, issued_delivery)
VALUES(@rid, @phone, @hash, @cand, @att, @exp, @ver, @sel, @wl, @fmt, @mode, @del)`,
		sql.Named("rid", row.RequestID),
		sql.Named("phone", row.Phone),
		sql.Named("hash", row.CodeHash),
		sql.Named("cand", row.CandidatesJSON),
		sql.Named("att", row.Attempts),
		sql.Named("exp", row.ExpiresAt.UTC()),
		sql.Named("ver", nullTime(row.VerifiedAt)),
		sql.Named("sel", nullInt64(row.SelectedPatient)),
		sql.Named("wl", boolToInt(row.Whitelisted)),
		sql.Named("fmt", row.Format),
		sql.Named("mode", row.IssuedMode),
		sql.Named("del", row.IssuedDelivery),
	)
	if err != nil {
		return fmt.Errorf("insert otp request: %w", err)
	}
	return nil
}

// DeliveryLock is the post-delivery snapshot. Scope is family only when exactly one group was delivered.
// Direct rows must not later be flipped to family. Excluded IDs are adults from the binding or mailbox
// group that were not delivered; family expand must never restore them.
type DeliveryLock struct {
	CodeHash       string
	CandidatesJSON string
	AccessScope    string
	RecipientKey   string
	RecipientCount int
	BaselineIDs    []int64
	ExcludedIDs    []int64
}

// SetCandidates replaces the profiles on a request that was created before delivery and records scope.
// Refuses after LockAddress (verified_at set) so rights cannot widen on re-confirm.
// RecipientKey is kept for direct as well as family; a direct row must not be cleared here.
func (r *Repo) SetCandidates(ctx context.Context, requestID string, lock DeliveryLock) error {
	if lock.AccessScope != AccessScopeFamily && lock.AccessScope != AccessScopeDirect {
		return fmt.Errorf("update otp request: scope")
	}
	baseline, err := marshalPatientIDs(lock.BaselineIDs)
	if err != nil {
		return fmt.Errorf("update otp request: %w", err)
	}
	excluded, err := marshalPatientIDs(lock.ExcludedIDs)
	if err != nil {
		return fmt.Errorf("update otp request: %w", err)
	}
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET code_hash = @hash, candidates = @cand,
    access_scope = @scope, recipient_key = @rkey, recipient_count = @rcnt,
    baseline_patient_ids = @base, excluded_patient_ids = @excl,
    candidates_version = 0
WHERE request_id = @rid AND used_at IS NULL AND verified_at IS NULL`,
		sql.Named("rid", requestID),
		sql.Named("hash", lock.CodeHash),
		sql.Named("cand", lock.CandidatesJSON),
		sql.Named("scope", lock.AccessScope),
		sql.Named("rkey", lock.RecipientKey),
		sql.Named("rcnt", lock.RecipientCount),
		sql.Named("base", baseline),
		sql.Named("excl", excluded),
	)
	if err != nil {
		return fmt.Errorf("update otp request: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update otp request: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("update otp request: missing")
	}
	return nil
}

// RewriteLockedCandidates updates the locked address-group candidates after LockAddress.
// Family web expand only: access_scope must stay family, recipient_key must match, and
// candidates_version must be the expected value. The version bumps atomically so a concurrent
// writer cannot apply a stale expansion. Direct scope is never rewritten into family.
// Any select proof issued against the previous candidate set is cleared.
func (r *Repo) RewriteLockedCandidates(ctx context.Context, requestID, candidates, recipientKey string, expectedVersion int) error {
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET candidates = @cand,
    candidates_version = candidates_version + 1,
    select_proof_hash = '',
    select_proof_expires_at = NULL
WHERE request_id = @rid
  AND used_at IS NULL
  AND verified_at IS NOT NULL
  AND access_scope = @scope
  AND recipient_key = @rkey
  AND candidates_version = @ver
  AND LOWER(TRIM(COALESCE(issued_delivery,''))) IN ('max', 'email')`,
		sql.Named("rid", requestID),
		sql.Named("cand", candidates),
		sql.Named("scope", AccessScopeFamily),
		sql.Named("rkey", recipientKey),
		sql.Named("ver", expectedVersion),
	)
	if err != nil {
		return fmt.Errorf("rewrite locked otp candidates: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rewrite locked otp candidates: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("rewrite locked otp candidates: missing")
	}
	return nil
}

func (r *Repo) Delete(ctx context.Context, requestID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM otp_requests WHERE request_id = @rid`, sql.Named("rid", requestID))
	return err
}

// DeleteExpired removes finished or past-TTL OTP rows so candidate JSON does not linger.
func (r *Repo) DeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
DELETE FROM otp_requests
WHERE expires_at < @now
   OR (used_at IS NOT NULL AND used_at < @now)`,
		sql.Named("now", now.UTC()),
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

const requestSelectCols = `request_id, phone, code_hash, candidates, attempts, expires_at, verified_at, selected_patient, whitelisted, created_at, used_at, format, issued_mode,
       COALESCE(issued_delivery,''), COALESCE(select_proof_hash,''), select_proof_expires_at,
       COALESCE(access_scope,''), COALESCE(recipient_key,''), COALESCE(recipient_count,0),
       COALESCE(baseline_patient_ids,'[]'), COALESCE(excluded_patient_ids,'[]'), COALESCE(candidates_version,0)`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRequest(sc rowScanner) (RequestRow, error) {
	var row RequestRow
	var wlInt int
	err := sc.Scan(
		&row.RequestID,
		&row.Phone,
		&row.CodeHash,
		&row.CandidatesJSON,
		&row.Attempts,
		&row.ExpiresAt,
		&row.VerifiedAt,
		&row.SelectedPatient,
		&wlInt,
		&row.CreatedAt,
		&row.UsedAt,
		&row.Format,
		&row.IssuedMode,
		&row.IssuedDelivery,
		&row.SelectProofHash,
		&row.SelectProofExpiresAt,
		&row.AccessScope,
		&row.RecipientKey,
		&row.RecipientCount,
		&row.BaselinePatientIDs,
		&row.ExcludedPatientIDs,
		&row.CandidatesVersion,
	)
	if err != nil {
		return RequestRow{}, err
	}
	row.Whitelisted = wlInt != 0
	return row, nil
}

func (r *Repo) Get(ctx context.Context, requestID string) (RequestRow, error) {
	return scanRequest(r.db.QueryRowContext(ctx, `
SELECT `+requestSelectCols+`
FROM otp_requests
WHERE request_id = @rid`,
		sql.Named("rid", requestID),
	))
}

// GetBySelectProof finds a verified, unused request by the one-time select proof hash.
func (r *Repo) GetBySelectProof(ctx context.Context, proofHash string) (RequestRow, error) {
	proofHash = strings.TrimSpace(proofHash)
	if proofHash == "" {
		return RequestRow{}, sql.ErrNoRows
	}
	return scanRequest(r.db.QueryRowContext(ctx, `
SELECT `+requestSelectCols+`
FROM otp_requests
WHERE select_proof_hash = @h AND used_at IS NULL AND verified_at IS NOT NULL`,
		sql.Named("h", proofHash),
	))
}

// SetSelectProof stores a one-time profile-selection proof (hash only — never the plaintext token).
// expectedVersion is a compare-and-swap on candidates_version: a concurrent candidate rewrite
// must not attach a proof to a newer set. A miss returns ErrConsumed.
func (r *Repo) SetSelectProof(ctx context.Context, requestID, proofHash string, expiresAt time.Time, expectedVersion int) error {
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET select_proof_hash=@h, select_proof_expires_at=@exp
WHERE request_id=@rid AND used_at IS NULL AND verified_at IS NOT NULL
  AND candidates_version = @ver`,
		sql.Named("h", proofHash),
		sql.Named("exp", expiresAt.UTC()),
		sql.Named("rid", requestID),
		sql.Named("ver", expectedVersion),
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConsumed
	}
	return nil
}

// MaxAttempts is how many codes one request may check, the right one included.
const MaxAttempts = 3

// SpendAttempt takes one attempt before the code is compared. False means none are left.
func (r *Repo) SpendAttempt(ctx context.Context, requestID string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests SET attempts = attempts + 1
WHERE request_id = @rid AND attempts < @max`,
		sql.Named("rid", requestID),
		sql.Named("max", MaxAttempts),
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r *Repo) MarkVerified(ctx context.Context, requestID string, t time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE otp_requests SET verified_at=@t WHERE request_id=@rid`, sql.Named("t", t.UTC()), sql.Named("rid", requestID))
	return err
}

// LockAddress keeps only the group whose code matched and stores that group's recipient_key.
// Access scope and recipient_count are left as delivery set them. An empty recipientKey does not
// clear a key already on the row, so direct is not wiped and a family key survives an empty retry.
func (r *Repo) LockAddress(ctx context.Context, requestID string, group AddressGroup, recipientKey string, t time.Time) (bool, error) {
	if recipientKey != "" {
		group.RecipientKey = recipientKey
	}
	payload, err := json.Marshal([]AddressGroup{group})
	if err != nil {
		return false, err
	}
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET verified_at=@t, candidates=@c, code_hash=@h,
    recipient_key = CASE WHEN @rkey <> '' THEN @rkey ELSE recipient_key END
WHERE request_id=@rid AND verified_at IS NULL AND used_at IS NULL`,
		sql.Named("t", t.UTC()),
		sql.Named("c", string(payload)),
		sql.Named("h", group.CodeHash),
		sql.Named("rkey", recipientKey),
		sql.Named("rid", requestID),
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// execer is *sql.Tx or *sql.Conn inside BEGIN IMMEDIATE.
type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// Consume marks the request used and records the profile. It succeeds once, in the caller's transaction.
// When proofHash is non-empty, the row must still carry that select proof and both expiries must be strictly after t.
// When proofHash is empty, the row must have no select proof (single-candidate completion).
// expectedVersion must still match candidates_version, so a rewrite between proof and select fails.
// t must be taken after the write lock is held so a wait for BEGIN IMMEDIATE cannot extend a lapsed TTL.
func (r *Repo) Consume(ctx context.Context, exec execer, requestID string, patientID int64, t time.Time, proofHash string, expectedVersion int) error {
	now := t.UTC()
	var (
		res sql.Result
		err error
	)
	if proofHash != "" {
		res, err = exec.ExecContext(ctx, `
UPDATE otp_requests
SET used_at=@t, selected_patient=@p, select_proof_hash='', select_proof_expires_at=NULL
WHERE request_id=@rid AND used_at IS NULL AND verified_at IS NOT NULL
  AND select_proof_hash=@h
  AND select_proof_expires_at IS NOT NULL
  AND select_proof_expires_at > @now
  AND expires_at > @now
  AND candidates_version = @ver`,
			sql.Named("t", now),
			sql.Named("p", patientID),
			sql.Named("rid", requestID),
			sql.Named("h", proofHash),
			sql.Named("now", now),
			sql.Named("ver", expectedVersion),
		)
	} else {
		res, err = exec.ExecContext(ctx, `
UPDATE otp_requests
SET used_at=@t, selected_patient=@p, select_proof_hash='', select_proof_expires_at=NULL
WHERE request_id=@rid AND used_at IS NULL AND verified_at IS NOT NULL
  AND COALESCE(select_proof_hash,'') = ''
  AND expires_at > @now
  AND candidates_version = @ver`,
			sql.Named("t", now),
			sql.Named("p", patientID),
			sql.Named("rid", requestID),
			sql.Named("now", now),
			sql.Named("ver", expectedVersion),
		)
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConsumed
	}
	return nil
}

func (r *Repo) MarkSelectedPatient(ctx context.Context, requestID string, patientID int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE otp_requests SET selected_patient=@p WHERE request_id=@rid`, sql.Named("p", patientID), sql.Named("rid", requestID))
	return err
}

func DecodeAddresses(row RequestRow) ([]AddressGroup, error) {
	if row.Format != FormatAddresses {
		return nil, ErrOldFormat
	}
	raw := strings.TrimSpace(row.CandidatesJSON)
	if raw == "" {
		return nil, errors.New("empty candidates")
	}
	var groups []AddressGroup
	if err := json.Unmarshal([]byte(raw), &groups); err != nil {
		return nil, err
	}
	for _, g := range groups {
		if g.CodeHash == "" || len(g.Candidates) == 0 {
			return nil, errors.New("empty address group")
		}
	}
	return groups, nil
}

func (r *Repo) DecodeCandidates(row RequestRow) ([]CandidatesItem, error) {
	if strings.TrimSpace(row.CandidatesJSON) == "" {
		return nil, errors.New("empty candidates")
	}
	var c []CandidatesItem
	if err := json.Unmarshal([]byte(row.CandidatesJSON), &c); err != nil {
		return nil, err
	}
	return c, nil
}

func nullTime(nt sql.NullTime) any {
	if nt.Valid {
		return nt.Time
	}
	return nil
}

func nullInt64(n sql.NullInt64) any {
	if n.Valid {
		return n.Int64
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func marshalPatientIDs(ids []int64) (string, error) {
	if ids == nil {
		ids = []int64{}
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ParsePatientIDs decodes a JSON int64 array. Empty text is an empty list.
func ParsePatientIDs(raw string) ([]int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return []int64{}, nil
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, err
	}
	if ids == nil {
		return []int64{}, nil
	}
	return ids, nil
}
