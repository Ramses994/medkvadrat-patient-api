package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/config"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/handler"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
)

type mockMaxOTP struct {
	mu      sync.Mutex
	calls   int
	lastPh  string
	lastTTL int
	err     error
}

func (m *mockMaxOTP) Deliver(_ context.Context, phone, _ string, ttl int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.lastPh = phone
	m.lastTTL = ttl
	return m.err
}

func (m *mockMaxOTP) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func TestOTP_Max_PilotSuccessAndVerify(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: ""}})
	mock := &mockMaxOTP{}
	s.MaxOTP = mock
	s.Config.Auth = config.AuthConfig{
		Mode:           "pilot",
		PilotWhitelist: []string{"79990000000"},
		PilotCode:      "PilotCode12ab",
	}

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatal(err)
	}
	if res.Delivery != "max" {
		t.Fatalf("delivery=%q", res.Delivery)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, "PilotCode12ab")
	if err != nil || verified.Access == "" {
		t.Fatalf("verify err=%v access=%q", err, verified.Access)
	}
}

func TestOTP_Max_NotLinked(t *testing.T) {
	s, lite, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrNotLinked}
	s.Config.Auth.Mode = "prod"

	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusNotFound, "MAX_NOT_LINKED") {
		t.Fatalf("err=%v", err)
	}
	var n int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM otp_requests`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("otp rows=%d err=%v", n, err)
	}
}

func TestOTP_Max_OutsideWhitelist(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	mock := &mockMaxOTP{}
	s.MaxOTP = mock
	s.Config.Auth = config.AuthConfig{
		Mode:           "pilot",
		PilotWhitelist: []string{"79991111111"},
		PilotCode:      "PilotCode12ab",
	}
	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusForbidden, "PILOT_ONLY") {
		t.Fatalf("err=%v", err)
	}
	if mock.callCount() != 0 {
		t.Fatal("must not call max for non-whitelist")
	}
}

func TestOTP_Max_UnavailableThenEmailWorks(t *testing.T) {
	s, _, sent, mock := otpServiceMock(t, nil)
	expectOTPPatients(mock, []otpRow{{id: 11, email: "a@example.com"}})
	expectOTPPatients(mock, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrUnavailable}
	s.Config.Auth.Mode = "prod"

	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") {
		t.Fatalf("err=%v", err)
	}
	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatal(err)
	}
	waitOTPMail(s)
	if sent["a@example.com"] == "" || res.Delivery != "email" {
		t.Fatalf("email path broken delivery=%q sent=%v", res.Delivery, sent)
	}
}

func TestOTP_Max_MissingChannelIsEmail(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	s.Config.Auth.Mode = "prod"
	res, err := requestOTP(s)
	if err != nil || res.Delivery != "email" || sent["a@example.com"] == "" {
		t.Fatalf("res=%+v sent=%v err=%v", res, sent, err)
	}
}

func TestOTP_Max_SharedRateLimit(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	maxMock := &mockMaxOTP{}
	s.MaxOTP = maxMock
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 2
	s.Config.OTP.RateWindowSeconds = 900
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "email"); err != nil {
		t.Fatal(err)
	}
	waitOTPMail(s)
	if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "max"); err != nil {
		t.Fatal(err)
	}
	_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "email")
	if !isCode(err, http.StatusTooManyRequests, "RATE_LIMITED") {
		t.Fatalf("want rate limit, got %v", err)
	}
}

func expectOTPPatients(mock sqlmock.Sqlmock, rows []otpRow) {
	rr := sqlmock.NewRows([]string{
		"PATIENTS_ID", "FULL_NAME", "EMAIL", "BIRTH_DATE", "NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
	})
	adultBirth := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range rows {
		rr.AddRow(row.id, "Profile", row.email, adultBirth, 0, 0, "79990000000", "", "")
	}
	mock.ExpectQuery("PATIENTS").WillReturnRows(rr)
}

func TestOTP_Max_InvalidChannel(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "sms")
	if !isCode(err, http.StatusBadRequest, "VALIDATION") {
		t.Fatalf("err=%v", err)
	}
}

func TestOTP_Max_HTTPHandlerChannel(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrNotLinked}
	s.Config.Auth.Mode = "prod"
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/otp/request", strings.NewReader(`{"phone":"79990000000","channel":"max"}`))
	handler.AuthHandler{Svc: s, Logger: s.Logger}.OTPRequest(w, req)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "MAX_NOT_LINKED") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}
