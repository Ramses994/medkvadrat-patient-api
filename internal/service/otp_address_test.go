package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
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
		t.Fatal(err)
	}
	if sent["a@example.com"] == "" || sent["b@example.com"] == "" || sent["a@example.com"] == sent["b@example.com"] {
		t.Fatal("each address needs its own code")
	}
	if _, ok := sent[""]; ok {
		t.Fatal("empty address was mailed")
	}

	// One mailbox code still unlocks the phone-scoped chooser (all adult cards on the number).
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["a@example.com"])
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	// Empty-email cards are omitted from prod address groups; both mailed adults must appear.
	if verified.Access != "" || verified.SelectToken == "" || !ids[11] || !ids[22] || ids[33] {
		t.Fatalf("want phone-scoped mailed adults, got access=%q ids=%v", verified.Access, ids)
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("token before select")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11)
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("select err=%v patient=%d", err, tokenPatient(t, lite))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("second select err=%v", err)
	}
	if n := tokenCount(t, lite); n != 1 || tokenPatient(t, lite) != 11 {
		t.Fatalf("tokens=%d patient=%d", n, tokenPatient(t, lite))
	}
}

func TestOTP_SharedMailboxSelectsOnce(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("mails=%d", len(sent))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatal(err)
	}
	if verified.Access != "" || len(verified.Candidates) != 2 {
		t.Fatalf("access empty=%v candidates=%d", verified.Access == "", len(verified.Candidates))
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if !ids[11] || !ids[22] {
		t.Fatalf("candidates=%v", ids)
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("token issued before the choice")
	}
	if verified.SelectToken == "" {
		t.Fatal("missing select_token")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22)
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 22 {
		t.Fatalf("select err=%v patient=%d", err, tokenPatient(t, lite))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("second select err=%v", err)
	}
	if tokenCount(t, lite) != 1 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_SelectAllowsOtherMailboxProfileOnSamePhone(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 12, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["a@example.com"])
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if verified.Access != "" || len(ids) != 3 || !ids[11] || !ids[12] || !ids[22] {
		t.Fatalf("access empty=%v candidates=%v", verified.Access == "", ids)
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("token issued before the choice")
	}
	if verified.SelectToken == "" {
		t.Fatal("missing select_token")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22)
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 22 || tokenCount(t, lite) != 1 {
		t.Fatalf("select other-mailbox profile err=%v tokens=%d patient=%d", err, tokenCount(t, lite), tokenPatient(t, lite))
	}
}

func TestOTP_ConcurrentSelectIssuesOneToken(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 12, email: "family@example.com"},
	})
	lite.SetMaxOpenConns(1)
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatal(err)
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
		t.Fatalf("ok=%d invalid=%d other=%v tokens=%d", okN, invalidN, other, tokenCount(t, lite))
	}
}

func TestOTP_PilotWhitelistUsesThePilotCode(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	pilotMode(s)
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 0 {
		t.Fatalf("sent=%d", len(sent))
	}
	if _, err := s.OTPVerify(context.Background(), res.RequestID, "000000"); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("fixed code err=%v", err)
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("fixed code issued a token")
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode)
	if err != nil || verified.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("verify err=%v", err)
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
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mssql.Close() })
	if rows != nil {
		rr := sqlmock.NewRows([]string{
			"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "POCHTA", "EMAIL", "BIRTH_DATE", "NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
		})
		adultBirth := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
		for _, row := range rows {
			birth := any(adultBirth)
			if row.noDefault {
				birth = row.birth
			} else if row.birth != nil {
				birth = row.birth
			}
			rr.AddRow(row.id, "Profile", "", "", row.pochta, row.email, birth, 0, 0, "79990000000", "", "")
		}
		mock.ExpectQuery("PATIENTS").WillReturnRows(rr)
	}

	lite, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lite.Close() })
	if err := store.Migrate(context.Background(), lite); err != nil {
		t.Fatal(err)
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
		t.Fatal(err)
	}
	if res.Delivery != "email" || sent["card@example.test"] == "" {
		t.Fatal("a chart mailbox must receive the code when the legacy column is empty")
	}
	if _, ok := sent[""]; ok {
		t.Fatal("empty address was mailed")
	}
}

func tokenPatient(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var pid int64
	if err := db.QueryRow(`SELECT patient_id FROM refresh_tokens`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

func tokenCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM refresh_tokens`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func isCode(err error, status int, code string) bool {
	var ae *apperr.AppError
	return errors.As(err, &ae) && ae.Status == status && ae.Code == code
}
