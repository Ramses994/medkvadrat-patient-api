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
}

// FormatAddresses marks a row that stores one code per mailbox. Rows written before it have format 0.
const FormatAddresses = 2

var ErrOldFormat = errors.New("otp request has the old format")

// AddressGroup is one mailbox: its code hash and the profiles that share it.
type AddressGroup struct {
	CodeHash   string           `json:"code_hash"`
	Candidates []CandidatesItem `json:"candidates"`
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

// SetCandidates replaces the profiles on a request that was created before delivery.
// Refuses after LockAddress (verified_at set) so rights cannot widen on re-confirm.
func (r *Repo) SetCandidates(ctx context.Context, requestID, codeHash, candidates string) error {
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET code_hash = @hash, candidates = @cand
WHERE request_id = @rid AND used_at IS NULL AND verified_at IS NULL`,
		sql.Named("rid", requestID),
		sql.Named("hash", codeHash),
		sql.Named("cand", candidates),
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
// Used for sole-recipient web adult expand (MAX or email) so select-patient ACL matches the chooser.
// Requires verified_at set, unused row, and issued_delivery max|email; does not change code_hash.
func (r *Repo) RewriteLockedCandidates(ctx context.Context, requestID, candidates string) error {
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET candidates = @cand
WHERE request_id = @rid
  AND used_at IS NULL
  AND verified_at IS NOT NULL
  AND LOWER(TRIM(COALESCE(issued_delivery,''))) IN ('max', 'email')`,
		sql.Named("rid", requestID),
		sql.Named("cand", candidates),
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

func (r *Repo) Get(ctx context.Context, requestID string) (RequestRow, error) {
	var row RequestRow
	var wlInt int
	err := r.db.QueryRowContext(ctx, `
SELECT request_id, phone, code_hash, candidates, attempts, expires_at, verified_at, selected_patient, whitelisted, created_at, used_at, format, issued_mode,
       COALESCE(issued_delivery,''), COALESCE(select_proof_hash,''), select_proof_expires_at
FROM otp_requests
WHERE request_id = @rid`,
		sql.Named("rid", requestID),
	).Scan(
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
	)
	if err != nil {
		return RequestRow{}, err
	}
	row.Whitelisted = wlInt != 0
	return row, nil
}

// GetBySelectProof finds a verified, unused request by the one-time select proof hash.
func (r *Repo) GetBySelectProof(ctx context.Context, proofHash string) (RequestRow, error) {
	proofHash = strings.TrimSpace(proofHash)
	if proofHash == "" {
		return RequestRow{}, sql.ErrNoRows
	}
	var row RequestRow
	var wlInt int
	err := r.db.QueryRowContext(ctx, `
SELECT request_id, phone, code_hash, candidates, attempts, expires_at, verified_at, selected_patient, whitelisted, created_at, used_at, format, issued_mode,
       COALESCE(issued_delivery,''), COALESCE(select_proof_hash,''), select_proof_expires_at
FROM otp_requests
WHERE select_proof_hash = @h AND used_at IS NULL AND verified_at IS NOT NULL`,
		sql.Named("h", proofHash),
	).Scan(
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
	)
	if err != nil {
		return RequestRow{}, err
	}
	row.Whitelisted = wlInt != 0
	return row, nil
}

// SetSelectProof stores a one-time profile-selection proof (hash only — never the plaintext token).
func (r *Repo) SetSelectProof(ctx context.Context, requestID, proofHash string, expiresAt time.Time) error {
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET select_proof_hash=@h, select_proof_expires_at=@exp
WHERE request_id=@rid AND used_at IS NULL AND verified_at IS NOT NULL`,
		sql.Named("h", proofHash),
		sql.Named("exp", expiresAt.UTC()),
		sql.Named("rid", requestID),
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("set select proof: missing")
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

// LockAddress keeps only the mailbox whose code matched. A second code cannot reopen the others.
func (r *Repo) LockAddress(ctx context.Context, requestID string, group AddressGroup, t time.Time) (bool, error) {
	payload, err := json.Marshal([]AddressGroup{group})
	if err != nil {
		return false, err
	}
	res, err := r.db.ExecContext(ctx, `
UPDATE otp_requests
SET verified_at=@t, candidates=@c, code_hash=@h
WHERE request_id=@rid AND verified_at IS NULL AND used_at IS NULL`,
		sql.Named("t", t.UTC()),
		sql.Named("c", string(payload)),
		sql.Named("h", group.CodeHash),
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
// t must be taken after the write lock is held so a wait for BEGIN IMMEDIATE cannot extend a lapsed TTL.
func (r *Repo) Consume(ctx context.Context, exec execer, requestID string, patientID int64, t time.Time, proofHash string) error {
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
  AND expires_at > @now`,
			sql.Named("t", now),
			sql.Named("p", patientID),
			sql.Named("rid", requestID),
			sql.Named("h", proofHash),
			sql.Named("now", now),
		)
	} else {
		res, err = exec.ExecContext(ctx, `
UPDATE otp_requests
SET used_at=@t, selected_patient=@p, select_proof_hash='', select_proof_expires_at=NULL
WHERE request_id=@rid AND used_at IS NULL AND verified_at IS NOT NULL
  AND COALESCE(select_proof_hash,'') = ''
  AND expires_at > @now`,
			sql.Named("t", now),
			sql.Named("p", patientID),
			sql.Named("rid", requestID),
			sql.Named("now", now),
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
