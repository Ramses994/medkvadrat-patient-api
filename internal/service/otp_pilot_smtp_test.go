package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
)

func TestOTP_Pilot_WithoutSMTP_UsesPilotDelivery(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	pilotMode(s)
	s.Config.SMTP.Host = ""
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if res.Delivery != "pilot" {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	if len(sent) != 0 {
		t.Fatalf("mails=%d", len(sent))
	}
	if _, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode); err != nil {
		t.Fatalf("verify_pilot class=%s", otpErrClass(err))
	}
}

func TestOTP_Pilot_WithSMTP_SendsUniqueCode(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	pilotMode(s)
	s.Config.SMTP.Host = "smtp.example.test"
	s.Config.SMTP.Port = 25
	s.Config.SMTP.TLSMode = "none"
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if res.Delivery != "email" {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	code := sent["a@example.com"]
	if code == "" || code == testPilotCode {
		t.Fatalf("mailed_code_unique empty_or_pilot=%t", code == testPilotCode)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, code)
	if err != nil || verified.Access == "" {
		t.Fatalf("verify_mailed class=%s access_empty=%t", otpErrClass(err), verified.Access == "")
	}
}

func TestOTP_Pilot_WithSMTP_MultiCardSameMailbox(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
	})
	pilotMode(s)
	s.Config.SMTP.Host = "smtp.example.test"
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal("otp_request")
	}
	waitOTPMail(s)
	if res.Delivery != "email" || sent["family@example.com"] == "" {
		t.Fatalf("delivery=%s mailed=%t", res.Delivery, sent["family@example.com"] != "")
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || len(verified.Candidates) != 2 {
		t.Fatalf("candidates=%d class=%s", len(verified.Candidates), otpErrClass(err))
	}
	if verified.SelectToken == "" {
		t.Fatal("missing_select_token")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22)
	if err != nil || tok.Access == "" {
		t.Fatalf("select class=%s", otpErrClass(err))
	}
}

func TestOTP_Pilot_WithSMTP_MixedCards_OnlyDeliverableGroups(t *testing.T) {
	// Pilot + real SMTP: store/mail only mailbox groups; drop email-less adults.
	s, lite, sent := otpService(t, []otpRow{
		{id: 11, email: "family@example.com"},
		{id: 22, email: "family@example.com"},
		{id: 33, email: ""},
		{id: 44, email: "other@example.com"},
	})
	pilotMode(s)
	s.Config.SMTP.Host = "smtp.example.test"
	s.Config.SMTP.Port = 25
	s.Config.SMTP.TLSMode = "none"
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal("otp_request")
	}
	waitOTPMail(s)
	if res.Delivery != "email" {
		t.Fatalf("delivery=%s", res.Delivery)
	}
	if len(sent) != 2 || sent["family@example.com"] == "" || sent["other@example.com"] == "" {
		t.Fatalf("recipients=%d", len(sent))
	}
	if _, ok := sent[""]; ok {
		t.Fatal("empty_recipient_mailed")
	}
	row, err := otp.NewRepo(lite).Get(context.Background(), res.RequestID)
	if err != nil {
		t.Fatal("otp_store")
	}
	groups, err := otp.DecodeAddresses(row)
	if err != nil {
		t.Fatal("otp_decode")
	}
	if len(groups) != 2 {
		t.Fatalf("stored_groups=%d", len(groups))
	}
	candN := 0
	for i, g := range groups {
		if len(g.Candidates) == 0 {
			t.Fatalf("empty_group check=%d", i+1)
		}
		candN += len(g.Candidates)
	}
	if candN != 3 {
		t.Fatalf("stored_candidates=%d", candN)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil {
		t.Fatal("otp_verify")
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if len(ids) != 2 || !ids[11] || !ids[22] || ids[33] || ids[44] {
		t.Fatalf("mailbox_scope n=%d", len(ids))
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 33); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("orphan_select class=%s", otpErrClass(err))
	}
}

func TestOTP_Max_NoAdultCard_DeliveryNone(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{})
	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if res.Delivery != otpDeliveryNone {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	if res.Delivery == "max" {
		t.Fatal("must not claim max delivery")
	}
}

func TestOTP_Email_NoCard_WithSMTP_DeliveryNone(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{})
	s.Config.SMTP.Host = "smtp.example.test"
	s.Config.SMTP.TLSMode = "none"
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if res.Delivery != otpDeliveryNone {
		t.Fatalf("delivery=%q", res.Delivery)
	}
}

func TestOTP_Max_NotLinked_StillEmailHint(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrNotLinked}
	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusNotFound, "MAX_NOT_LINKED") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
}
