package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilotlk"
)

func TestOTP_SelectCandidatesUseSafeLabels(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if len(verified.Candidates) != 2 {
		t.Fatalf("candidates=%d", len(verified.Candidates))
	}
	for i, c := range verified.Candidates {
		if c.Label == "" || strings.Contains(c.Label, "@") {
			t.Fatalf("candidate %d label unsafe", i)
		}
		// Fixtures share the same synthetic NOM; collision suffix expected on 2nd.
		if strings.ContainsAny(c.Label, "0123456789") && !strings.Contains(c.Label, "·") && !strings.HasPrefix(c.Label, "Профиль ") {
			t.Fatalf("candidate %d unexpected digits", i)
		}
	}
	if verified.Candidates[0].Label == verified.Candidates[1].Label {
		t.Fatal("colliding labels must be disambiguated")
	}
	if !strings.Contains(verified.Candidates[1].Label, " · 2") {
		t.Fatal("second collision needs ordinal suffix")
	}
}

func TestOTP_SelectProofOneTimeAndAbsentFromAudit(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))

	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify class=%s token_empty=%t", otpErrClass(err), verified.SelectToken == "")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11)
	if err != nil || tok.Access == "" {
		t.Fatalf("select class=%s", otpErrClass(err))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("reuse class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 1 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
	log := out.String()
	if verified.SelectToken != "" && strings.Contains(log, verified.SelectToken) {
		t.Fatal("select_token leaked into audit log")
	}
	assertLogNoPII(t, log)
}

func TestOTP_SelectProofExpires(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
	hash := otp.HashSelectProof(verified.SelectToken)
	if _, err := lite.Exec(
		`UPDATE otp_requests SET select_proof_expires_at=? WHERE select_proof_hash=?`,
		time.Now().Add(-time.Second), hash,
	); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("expired_select class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_PilotRequestsStaleAfterSMTPEnabled(t *testing.T) {
	s, lite, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	pilotMode(s)
	s.Config.SMTP.Host = ""
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if res.Delivery != "pilot" {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	// Turn SMTP on — opaque pilot requests must no longer verify or select.
	s.Config.SMTP.Host = "smtp.example.test"
	s.Config.SMTP.TLSMode = "none"
	if _, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("verify_after_smtp class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_EmptyIssuedDeliveryStaleWhenSMTPEnabled(t *testing.T) {
	// Pre-migration rows have empty issued_delivery; with SMTP they must be refused.
	s, lite, _ := otpService(t, nil)
	hash := otp.HashCodeHMAC("246813", "test-secret")
	groups := []otp.AddressGroup{{
		CodeHash:   hash,
		Candidates: []otp.CandidatesItem{{PatientID: 11, FullName: "Profile"}},
	}}
	payload, err := jsonMarshalAddresses(groups)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if err := otp.NewRepo(lite).Create(context.Background(), otp.RequestRow{
		RequestID:      "legacy-empty-delivery",
		Phone:          "79990000000",
		CodeHash:       `["` + hash + `"]`,
		CandidatesJSON: payload,
		ExpiresAt:      time.Now().Add(5 * time.Minute),
		Format:         otp.FormatAddresses,
		IssuedMode:     "prod",
		IssuedDelivery: "",
	}); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	s.Config.SMTP.Host = "smtp.example.test"
	s.Config.SMTP.TLSMode = "none"
	if _, err := s.OTPVerify(context.Background(), "legacy-empty-delivery", "246813"); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("legacy_delivery class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_AllowCheckUsesOpenTX_NoHang(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	lite.SetMaxOpenConns(1)
	s.LKWhitelist = pilotlk.New(lite)
	trueV := true
	s.Config.Auth.EnforceWhitelist = &trueV
	s.Config.Auth.PilotWhitelist = nil
	if _, err := lite.Exec(`INSERT INTO pilot_lk_phones(phone, patient_id, comment, added_by, updated_by, created_at, updated_at)
VALUES('79990000000', 11, '', '1', '1', datetime('now'), datetime('now'))`); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}

	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}

	done := make(chan error, 1)
	go func() {
		_, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("select class=%s", otpErrClass(err))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("select hung — allow check must use open TX")
	}
}

func TestOTP_SelectConcurrentDashboardRevoke(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	// Two conns: revoke can race the select TX; SQLite serializes writes so outcomes are ok|pilot|invalid.
	lite.SetMaxOpenConns(2)
	s.LKWhitelist = pilotlk.New(lite)
	trueV := true
	s.Config.Auth.EnforceWhitelist = &trueV
	s.Config.Auth.PilotWhitelist = nil
	if _, err := lite.Exec(`INSERT INTO pilot_lk_phones(phone, patient_id, comment, added_by, updated_by, created_at, updated_at)
VALUES('79990000000', 11, '', '1', '1', datetime('now'), datetime('now'))`); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}

	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var outcomes []string
	run := func(fn func() string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := fn()
			mu.Lock()
			outcomes = append(outcomes, o)
			mu.Unlock()
		}()
	}
	run(func() string {
		_, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11)
		if err == nil {
			return "ok"
		}
		if isCode(err, 403, "PILOT_ONLY") {
			return "pilot"
		}
		if isCode(err, 401, "OTP_INVALID") {
			return "invalid"
		}
		return "other"
	})
	run(func() string {
		_, err := lite.Exec(`DELETE FROM pilot_lk_phones WHERE phone='79990000000'`)
		if err != nil {
			return "del_err"
		}
		return "deleted"
	})
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	okN, pilotN, delN := 0, 0, 0
	for _, o := range outcomes {
		switch o {
		case "ok":
			okN++
		case "pilot", "invalid":
			pilotN++
		case "deleted":
			delN++
		default:
			t.Fatalf("outcomes_n=%d unexpected=%t", len(outcomes), true)
		}
	}
	if delN != 1 || okN+pilotN != 1 || tokenCount(t, lite) > 1 {
		t.Fatalf("del=%d ok=%d pilot=%d tokens=%d", delN, okN, pilotN, tokenCount(t, lite))
	}
}

func jsonMarshalAddresses(groups []otp.AddressGroup) (string, error) {
	b, err := json.Marshal(groups)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func TestOTP_SelectProofExactExpiry(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
	hash := otp.HashSelectProof(verified.SelectToken)
	exp := time.Now().UTC().Add(-time.Second)
	if _, err := lite.Exec(
		`UPDATE otp_requests SET select_proof_expires_at=? WHERE select_proof_hash=?`,
		exp, hash,
	); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("expiry class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_ConsumeTTLSampledAfterWriteLock(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	lite.SetMaxOpenConns(2)
	if _, err := lite.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
	exp := time.Now().UTC().Add(250 * time.Millisecond)
	hash := otp.HashSelectProof(verified.SelectToken)
	if _, err := lite.Exec(
		`UPDATE otp_requests SET expires_at=?, select_proof_expires_at=? WHERE select_proof_hash=?`,
		exp, exp, hash,
	); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}

	ctx := context.Background()
	hold, err := lite.Conn(ctx)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	t.Cleanup(func() { _ = hold.Close() })
	if _, err := hold.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	t.Cleanup(func() { _, _ = hold.ExecContext(context.Background(), "ROLLBACK") })

	done := make(chan error, 1)
	go func() {
		_, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11)
		done <- err
	}()
	time.Sleep(400 * time.Millisecond)
	if _, err := hold.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	select {
	case err := <-done:
		if !isCode(err, 401, "OTP_INVALID") && !isCode(err, 401, "OTP_EXPIRED") {
			t.Fatalf("select_lock_wait class=%s", otpErrClass(err))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("select hung")
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_SelectProofReplacedOnReverify(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	first, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || first.SelectToken == "" {
		t.Fatalf("first_verify class=%s", otpErrClass(err))
	}
	second, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || second.SelectToken == "" || second.SelectToken == first.SelectToken {
		t.Fatalf("second_verify class=%s same_token=%t", otpErrClass(err), second.SelectToken == first.SelectToken)
	}
	if _, err := s.OTPSelectPatient(context.Background(), first.SelectToken, 11); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("old_proof class=%s", otpErrClass(err))
	}
	tok, err := s.OTPSelectPatient(context.Background(), second.SelectToken, 11)
	if err != nil || tok.Access == "" || tokenCount(t, lite) != 1 {
		t.Fatalf("new_proof class=%s tokens=%d", otpErrClass(err), tokenCount(t, lite))
	}
}

func TestOTP_SelectRechecksPilotAllow(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	pilotMode(s)
	s.Config.SMTP.Host = "smtp.example.test"
	s.Config.SMTP.TLSMode = "none"

	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
	// Revoke pilot allow after verify — select must re-check and refuse.
	s.Config.Auth.PilotWhitelist = []string{"79991111111"}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 403, "PILOT_ONLY") {
		t.Fatalf("select_after_revoke class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}
