package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
)

func TestOTP_Pilot_WithoutSMTP_UsesPilotDelivery(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	pilotMode(s)
	s.Config.SMTP.Host = ""
	res, err := requestOTP(s)
	if err != nil {
		t.Fatal(err)
	}
	waitOTPMail(s)
	if res.Delivery != "pilot" {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	if len(sent) != 0 {
		t.Fatalf("mails=%d", len(sent))
	}
	if _, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode); err != nil {
		t.Fatalf("verify pilot code: %v", err)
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
		t.Fatal(err)
	}
	waitOTPMail(s)
	if res.Delivery != "email" {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	code := sent["a@example.com"]
	if code == "" || code == testPilotCode {
		t.Fatalf("expected unique mailed code, got empty_or_pilot=%v", code == testPilotCode)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, code)
	if err != nil || verified.Access == "" {
		t.Fatalf("verify mailed code err=%v access_empty=%v", err, verified.Access == "")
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
		t.Fatal(err)
	}
	waitOTPMail(s)
	if res.Delivery != "email" || sent["family@example.com"] == "" {
		t.Fatalf("delivery=%q mailed=%v", res.Delivery, sent["family@example.com"] != "")
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, sent["family@example.com"])
	if err != nil || len(verified.Candidates) != 2 {
		t.Fatalf("candidates=%d err=%v", len(verified.Candidates), err)
	}
	if verified.SelectToken == "" {
		t.Fatal("missing select_token")
	}
	tok, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 22)
	if err != nil || tok.Access == "" {
		t.Fatalf("select err=%v", err)
	}
}

func TestOTP_Max_NoAdultCard_DeliveryNone(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{})
	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatal(err)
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
		t.Fatal(err)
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
		t.Fatalf("err=%v", err)
	}
}
