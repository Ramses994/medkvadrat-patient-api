package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/apperr"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/config"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/handler"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
	_ "modernc.org/sqlite"
)

func TestOTP_CodeOpensOnlyItsAddress(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
		{id: 33, email: ""},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal("otp_request")
	}
	if sent["a@example.com"] == "" || sent["b@example.com"] == "" || sent["a@example.com"] == sent["b@example.com"] {
		t.Fatal("each address needs its own code")
	}
	if _, ok := sent[""]; ok {
		t.Fatal("empty address was mailed")
	}

	// One mailbox code unlocks only that confirmed mailbox — not other mailboxes
	// and not email-less adults that merely share the phone.
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["a@example.com"])
	if err != nil || verified.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("verify class=%s patient=%d access_empty=%t", otpErrClass(err), tokenPatient(t, lite), verified.Access == "")
	}
	if len(verified.Candidates) != 0 || verified.SelectToken != "" {
		t.Fatalf("foreign_candidates n=%d", len(verified.Candidates))
	}
	if _, err := s.OTPSelectPatient(context.Background(), res.RequestID, 22); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("other_mailbox_select class=%s", otpErrClass(err))
	}
	if _, err := s.OTPSelectPatient(context.Background(), res.RequestID, 33); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("orphan_select class=%s", otpErrClass(err))
	}
	if n := tokenCount(t, lite); n != 1 || tokenPatient(t, lite) != 11 {
		t.Fatalf("tokens=%d patient=%d", n, tokenPatient(t, lite))
	}
}

func TestOTP_Email_MissingAndInvalidAddressExcluded(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: ""},
		{id: 33, pochta: "not-an-email", email: "also bad"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal("otp_request")
	}
	if len(sent) != 1 || sent["family@example.com"] == "" {
		t.Fatalf("mails=%d", len(sent))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatal("otp_verify")
	}
	// Mobile one-shot for a single confirmed mailbox card.
	if verified.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("access_empty=%t patient=%d", verified.Access == "", tokenPatient(t, lite))
	}
	if len(verified.Candidates) != 0 {
		t.Fatalf("candidates=%d", len(verified.Candidates))
	}
}

func TestOTP_Email_SelectOutsideMailboxForbidden(t *testing.T) {
	// Mobile stays mailbox-scoped: multi-mailbox phone does not unlock siblings.
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
		{id: 33, email: "other@example.com"},
		{id: 44, email: ""},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal("otp_request")
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatal("otp_verify")
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if verified.Access != "" || verified.SelectToken == "" || len(ids) != 2 || !ids[11] || !ids[22] || ids[33] || ids[44] {
		t.Fatalf("mailbox_scope check=1 access=%t n=%d", verified.Access != "", len(ids))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 33); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("outside_mailbox check=2 class=%s", otpErrClass(err))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 44); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("missing_email check=3 class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("token_before_allowed_select")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11)
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("allowed_select check=4 class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Email_WebSoleMailboxExpandsAdultChooser(t *testing.T) {
	// Sole deliverable mailbox: web chooser lists every MIS card on the phone (email-less + child).
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	child := time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: ""},
		{id: 33, email: "", birth: child},
	}
	expectOTPPatientsN(sqlMock, rows, 4) // request + expand + select recheck + membership
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	code := sent["family@example.com"]
	if code == "" {
		t.Fatal("check=2 class=no_code")
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, code, "")
	if err != nil {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	if verified.SelectToken == "" || len(verified.Candidates) != 3 {
		t.Fatalf("check=4 chooser_n=%d", len(verified.Candidates))
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if !ids[11] || !ids[22] || !ids[33] {
		t.Fatalf("check=5 expand_ids n=%d", len(ids))
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 33, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 33 {
		t.Fatalf("check=6 child_select class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Email_WebSelectRejectsStalePhoneMembership(t *testing.T) {
	// Chooser slot must die when the card no longer matches the OTP phone in MIS.
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "family@example.com"}, {id: 22, email: ""}}
	expectOTPPatientsN(sqlMock, rows, 2)                                            // request + expand
	expectOTPPatientsN(sqlMock, []otpRow{{id: 11, email: "family@example.com"}}, 2) // select recheck + membership: 22 gone
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, sent["family@example.com"], "")
	if err != nil || len(verified.Candidates) != 2 {
		t.Fatalf("check=2 class=%s n=%d", otpErrClass(err), len(verified.Candidates))
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 22, ""); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("check=3 stale_forbid class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=4 token_after_stale")
	}
}

func TestOTP_Email_MailboxCountChangeRequiresReauth(t *testing.T) {
	s, _, sent, sqlMock := otpServiceMock(t, nil)
	expectOTPPatientsN(sqlMock, []otpRow{{id: 11, email: "a@example.com"}}, 1)
	expectOTPPatientsN(sqlMock, []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}, 1)
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	code := sent["a@example.com"]
	if code == "" {
		t.Fatal("check=2 class=no_code")
	}
	if _, err := s.WebOTPVerify(context.Background(), res.RequestID, code, ""); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("check=3 count_reauth class=%s", otpErrClass(err))
	}
}

func TestOTP_Email_WebMultiMailboxMutualForbid(t *testing.T) {
	// Two independent mailboxes: web verify of one must not unlock the other mailbox's adults.
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
	}
	expectOTPPatientsN(sqlMock, rows, 2) // request + verify re-read that refuses expand
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	code := sent["a@example.com"]
	if code == "" || sent["b@example.com"] == "" || code == sent["b@example.com"] {
		t.Fatal("check=2 class=codes")
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, code, "")
	if err != nil {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	if verified.SelectToken == "" || len(verified.Candidates) != 1 || verified.Candidates[0].PatientID != 11 {
		t.Fatalf("check=4 chooser_n=%d", len(verified.Candidates))
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 22, ""); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("check=5 mutual_forbid class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 token_after_forbid")
	}
}

func TestOTP_SharedMailboxSelectsOnce(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	if len(sent) != 1 {
		t.Fatalf("check=2 mails=%d", len(sent))
	}
	var code string
	for _, c := range sent {
		code = c
		break
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, code)
	if err != nil {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	if verified.Access != "" || len(verified.Candidates) != 2 {
		t.Fatalf("check=4 access_empty=%t n=%d", verified.Access == "", len(verified.Candidates))
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if !ids[11] || !ids[22] {
		t.Fatalf("check=5 cand_n=%d", len(ids))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 token_before_choice")
	}
	if verified.SelectToken == "" {
		t.Fatal("check=7 missing_select_token")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22)
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 22 {
		t.Fatalf("check=8 class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("check=9 class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 1 {
		t.Fatalf("check=10 tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_SelectRejectsOtherMailboxProfileOnSamePhone(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 12, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["a@example.com"])
	if err != nil {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	// Confirmed mailbox only: both adults on a@, not the other mailbox.
	if verified.Access != "" || verified.SelectToken == "" || len(ids) != 2 || !ids[11] || !ids[12] || ids[22] {
		t.Fatalf("access_empty=%t cand_n=%d has11=%t has12=%t has22=%t", verified.Access == "", len(ids), ids[11], ids[12], ids[22])
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("token issued before the choice")
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("other mailbox select class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d want 0 after rejected foreign select", tokenCount(t, lite))
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 12)
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 12 || tokenCount(t, lite) != 1 {
		t.Fatalf("select allowed class=%s tokens=%d patient=%d", otpErrClass(err), tokenCount(t, lite), tokenPatient(t, lite))
	}
}

func TestOTP_ConcurrentSelectIssuesOneToken(t *testing.T) {
	rows := []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 12, email: "family@example.com"},
	}
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	// Each select re-reads the phone for the recipient check and for membership.
	expectOTPPatientsN(sqlMock, rows, 40)
	lite.SetMaxOpenConns(1)
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if verified.Access != "" || len(verified.Candidates) != 2 || tokenCount(t, lite) != 0 {
		t.Fatal("verify should offer both profiles and issue no token")
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	okN, invalidN := 0, 0
	var other []error
	ids := []int64{11, 12, 11, 12, 11, 12, 11, 12}
	for _, id := range ids {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			_, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, id)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				okN++
			case isCode(err, 401, "OTP_INVALID"):
				invalidN++
			default:
				other = append(other, err)
			}
		}(id)
	}
	wg.Wait()
	if okN != 1 || invalidN != 7 || len(other) != 0 || tokenCount(t, lite) != 1 {
		classes := make([]string, 0, len(other))
		for _, err := range other {
			classes = append(classes, otpErrClass(err))
		}
		t.Fatalf("ok=%d invalid=%d other_n=%d classes=%s tokens=%d", okN, invalidN, len(other), strings.Join(classes, ","), tokenCount(t, lite))
	}
}

func TestOTP_PilotWhitelistUsesThePilotCode(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	pilotMode(s)
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if len(sent) != 0 {
		t.Fatalf("sent=%d", len(sent))
	}
	if _, err := s.OTPVerify(context.Background(), res.RequestID, "000000"); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("fixed_code class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("fixed code issued a token")
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode)
	if err != nil || verified.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
}

const testPilotCode = "Pilot2026code"

func pilotMode(s *Services) {
	s.Config.Auth.Mode = "pilot"
	s.Config.Auth.PilotWhitelist = []string{"79990000000"}
	s.Config.Auth.PilotCode = testPilotCode
}

type otpRow struct {
	id        int64
	email     string
	pochta    string
	birth     any // time.Time or nil; empty means adult default for fixtures
	noDefault bool
}

func otpService(t *testing.T, rows []otpRow) (*Services, *sql.DB, map[string]string) {
	t.Helper()
	s, lite, sent, _ := otpServiceMock(t, rows)
	return s, lite, sent
}

// otpServiceMock expects one Medialog search only when rows are given.
func otpServiceMock(t *testing.T, rows []otpRow) (*Services, *sql.DB, map[string]string, sqlmock.Sqlmock) {
	t.Helper()
	mssql, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(
		func(_, _ string) error { return nil },
	)))
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	t.Cleanup(func() { _ = mssql.Close() })
	if rows != nil {
		// Spare identical PATIENTS lookups for request + optional web expand + select membership re-check.
		expectOTPPatientsN(mock, rows, 8)
	}

	lite, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	t.Cleanup(func() { _ = lite.Close() })
	if err := store.Migrate(context.Background(), lite); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	sent := map[string]string{}
	var sentMu sync.Mutex
	prev := sendOTPMail
	sendOTPMail = func(_ context.Context, _ *Services, email, code string) error {
		sentMu.Lock()
		defer sentMu.Unlock()
		sent[email] = code
		return nil
	}
	t.Cleanup(func() { sendOTPMail = prev })
	s := &Services{
		MSSQL:  mssql,
		SQLite: lite,
		Repos:  repo.New(mssql),
		Logger: slog.New(slog.DiscardHandler),
		Config: config.Config{
			Auth: config.AuthConfig{Mode: "prod"},
			OTP:  config.OTPConfig{HMACSecret: "test-secret", TTLSeconds: 300},
			JWT:  config.JWTConfig{Secret: "jwt-secret", Issuer: "test", AccessTTLMin: 15, RefreshTTLDays: 30},
		},
	}
	t.Cleanup(func() { _ = s.StopOTPMail(context.Background()) })
	return s, lite, sent, mock
}

// requestOTP asks for a code and waits until the queued letters are handed to sendOTPMail.
func requestOTP(s *Services) (handler.OTPRequestResult, error) {
	ctx := context.Background()
	res, err := s.OTPRequest(ctx, "79990000000", "127.0.0.1", "")
	waitOTPMail(s)
	return res, err
}

func waitOTPMail(s *Services) { s.otpMail().pending.Wait() }

func TestOTP_ChartMailboxIsUsedWhenLegacyIsEmpty(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{{id: 11, pochta: "card@example.test"}})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if res.Delivery != "email" || sent["card@example.test"] == "" {
		t.Fatal("a chart mailbox must receive the code when the legacy column is empty")
	}
	if _, ok := sent[""]; ok {
		t.Fatal("empty address was mailed")
	}
}

func TestOTP_Email_ThreeSharedMailboxChooser(t *testing.T) {
	// Three adults with the same confirmed ChartEmail → chooser shows all three.
	// Empty ChartEmail orphan stays out of the mailbox group (ACL).
	s, _, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
		{id: 33, email: "family@example.com"},
		{id: 44, email: ""},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	if len(sent) != 1 {
		t.Fatalf("check=2 mails=%d", len(sent))
	}
	var code string
	for _, c := range sent {
		code = c
		break
	}
	if code == "" {
		t.Fatal("check=3 empty_code")
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, code)
	if err != nil {
		t.Fatalf("check=4 class=%s", otpErrClass(err))
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if len(ids) != 3 || !ids[11] || !ids[22] || !ids[33] || ids[44] {
		t.Fatalf("check=5 cand_n=%d has11=%t has22=%t has33=%t has44=%t", len(ids), ids[11], ids[22], ids[33], ids[44])
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 44); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("check=6 orphan_select class=%s", otpErrClass(err))
	}
}

func tokenPatient(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var pid int64
	if err := db.QueryRow(`SELECT patient_id FROM refresh_tokens`).Scan(&pid); err != nil {
		t.Fatalf("token_patient class=%s", otpErrClass(err))
	}
	return pid
}

func tokenCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM refresh_tokens`).Scan(&n); err != nil {
		t.Fatalf("token_count class=%s", otpErrClass(err))
	}
	return n
}

func isCode(err error, status int, code string) bool {
	var ae *apperr.AppError
	return errors.As(err, &ae) && ae.Status == status && ae.Code == code
}

// otpErrClass reports only status/code (or "nil"/"other") — never raw error text.
func otpErrClass(err error) string {
	if err == nil {
		return "nil"
	}
	var ae *apperr.AppError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return "other"
}
