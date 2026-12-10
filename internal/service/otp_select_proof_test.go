package service

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
)

func TestOTP_SelectCandidatesUseSafeLabels(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatal(err)
	}
	if len(verified.Candidates) != 2 {
		t.Fatalf("candidates=%d", len(verified.Candidates))
	}
	for i, c := range verified.Candidates {
		if c.Label == "" || strings.Contains(c.Label, "@") {
			t.Fatalf("candidate %d label unsafe", i)
		}
	}
	if verified.Candidates[0].Label != "Профиль 1" || verified.Candidates[1].Label != "Профиль 2" {
		t.Fatalf("labels=%q %q", verified.Candidates[0].Label, verified.Candidates[1].Label)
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
		t.Fatal(err)
	}
	waitOTPMail(s)
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify err=%v token_empty=%v", err, verified.SelectToken == "")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11)
	if err != nil || tok.Access == "" {
		t.Fatalf("select err=%v", err)
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22); !isCode(err, 401, "OTP_INVALID") {
		t.Fatalf("reuse err=%v", err)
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
		t.Fatal(err)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify err=%v", err)
	}
	hash := otp.HashSelectProof(verified.SelectToken)
	if _, err := lite.Exec(
		`UPDATE otp_requests SET select_proof_expires_at=? WHERE select_proof_hash=?`,
		time.Now().Add(-time.Second), hash,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("expired select err=%v", err)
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
		t.Fatal(err)
	}
	if res.Delivery != "pilot" {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	// Turn SMTP on — opaque pilot requests must no longer verify or select.
	s.Config.SMTP.Host = "smtp.example.test"
	s.Config.SMTP.TLSMode = "none"
	if _, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("verify after SMTP on err=%v", err)
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}

func TestOTP_SelectProofExactExpiry(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify err=%v", err)
	}
	hash := otp.HashSelectProof(verified.SelectToken)
	exp := time.Now().UTC().Truncate(time.Second)
	if _, err := lite.Exec(
		`UPDATE otp_requests SET select_proof_expires_at=? WHERE select_proof_hash=?`,
		exp, hash,
	); err != nil {
		t.Fatal(err)
	}
	// Freeze "now" at the exact expiry instant via DB clock isn't possible; set expiry to now and sleep 0 —
	// otpTimeExpired treats now >= exp as expired, so a proof set to a past-or-equal second must fail.
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("exact/past expiry err=%v", err)
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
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
		t.Fatal(err)
	}
	waitOTPMail(s)
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("verify err=%v", err)
	}
	// Revoke pilot allow after verify — select must re-check and refuse.
	s.Config.Auth.PilotWhitelist = []string{"79991111111"}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 403, "PILOT_ONLY") {
		t.Fatalf("select after revoke err=%v", err)
	}
	if tokenCount(t, lite) != 0 {
		t.Fatalf("tokens=%d", tokenCount(t, lite))
	}
}
