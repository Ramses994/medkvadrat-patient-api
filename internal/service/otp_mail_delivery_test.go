package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/ratelimit"
)

func assertLogNoPII(t *testing.T, log string) {
	t.Helper()
	for i, bad := range []string{"@", "example.com", "79990000000", "Profile", "123456", "111111", "222222", "PilotCode"} {
		if strings.Contains(log, bad) {
			t.Fatalf("check=%d class=pii_in_log found=%t", i+1, true)
		}
	}
}

func TestOTPMail_QueueRejectCleansReservation(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateWindowSeconds = 900
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))

	release := make(chan struct{})
	sendOTPMail = func(context.Context, *Services, string, string) error {
		<-release
		return nil
	}
	// Saturate workers + buffer so the next enqueue fails.
	_ = s.otpMail()
	time.Sleep(20 * time.Millisecond)
	padded := 0
	for {
		err := s.enqueueOTPMail(otpMailJob{
			requestID:  "pad",
			recipients: []otpMailRecipient{{email: "pad@example.com", code: "000000"}},
			expiresAt:  time.Now().Add(time.Hour),
		})
		if err != nil {
			break
		}
		padded++
		if padded > otpMailQueueSize+otpMailWorkers+10 {
			t.Fatal("queue never filled")
		}
	}
	if padded < otpMailQueueSize {
		t.Fatalf("padded=%d, queue not saturated", padded)
	}

	for i := 0; i < 5; i++ {
		expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	}
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}}) // success after drain
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}}) // optional max later

	for i := 0; i < 5; i++ {
		_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.8", "email")
		if !isCode(err, http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE") {
			t.Fatalf("queue_reject #%d class=%s", i, otpErrClass(err))
		}
	}
	if n := otpRowCount(t, lite); n != 0 {
		t.Fatalf("otp rows after queue rejects=%d", n)
	}
	var reserved int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM rate_limit_reservations WHERE scope='otp_phone' AND rl_key='79990000000'`).Scan(&reserved); err != nil || reserved != 0 {
		t.Fatalf("reservations_left=%d scan_err=%t", reserved, err != nil)
	}
	assertLogNoPII(t, out.String())

	close(release)
	waitOTPMail(s)

	sendOTPMail = func(context.Context, *Services, string, string) error { return nil }
	res, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.8", "email")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if res.Delivery != "email" {
		t.Fatalf("delivery=%s request_empty=%t", res.Delivery, res.RequestID == "")
	}
}

func TestOTPMail_ExpiredBeforeSendCleans(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))

	release := make(chan struct{})
	var sent atomic.Int32
	sendOTPMail = func(context.Context, *Services, string, string) error {
		<-release
		sent.Add(1)
		return nil
	}
	// Block both workers with pad jobs.
	start := time.Now()
	var offset atomic.Int64
	otpMailNow = func() time.Time { return start.Add(time.Duration(offset.Load())) }
	t.Cleanup(func() { otpMailNow = time.Now })
	_ = s.enqueueOTPMail(otpMailJob{requestID: "pad1", recipients: []otpMailRecipient{{email: "p@example.com", code: "1"}}, expiresAt: start.Add(time.Hour)})
	_ = s.enqueueOTPMail(otpMailJob{requestID: "pad2", recipients: []otpMailRecipient{{email: "p@example.com", code: "2"}}, expiresAt: start.Add(time.Hour)})

	done := make(chan error, 1)
	go func() {
		_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.9", "email")
		done <- err
	}()
	deadlineQueued := time.Now().Add(2 * time.Second)
	for otpRowCount(t, lite) == 0 {
		if time.Now().After(deadlineQueued) {
			t.Fatal("otp was not queued")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Expire the real job while it waits behind pads (OTP TTL is 300s by default).
	offset.Store(int64(10 * time.Minute))
	close(release)
	if err := <-done; !isCode(err, http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if otpRowCount(t, lite) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("otp still present")
		}
		time.Sleep(20 * time.Millisecond)
	}
	var reserved int
	_ = lite.QueryRow(`SELECT COUNT(*) FROM rate_limit_reservations WHERE scope='otp_phone'`).Scan(&reserved)
	if reserved != 0 {
		t.Fatalf("reservations=%d", reserved)
	}
	log := out.String()
	if !strings.Contains(log, "reason=expired") {
		t.Fatalf("check=1 class=expired_marker found=false")
	}
	assertLogNoPII(t, log)
}

func TestOTPMail_SMTPFailCleansAndFreesQuota(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))
	sendOTPMail = func(context.Context, *Services, string, string) error {
		return errors.New("smtp down")
	}

	for i := 0; i < 6; i++ {
		expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	}
	for i := 0; i < 5; i++ {
		if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.10", "email"); !isCode(err, http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE") {
			t.Fatalf("req #%d class=%s", i, otpErrClass(err))
		}
	}
	if n := otpRowCount(t, lite); n != 0 {
		t.Fatalf("otp rows=%d", n)
	}
	var reserved int
	_ = lite.QueryRow(`SELECT COUNT(*) FROM rate_limit_reservations WHERE scope='otp_phone'`).Scan(&reserved)
	if reserved != 0 {
		t.Fatalf("reservations=%d", reserved)
	}

	sendOTPMail = func(context.Context, *Services, string, string) error { return nil }
	if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.10", "email"); err != nil {
		t.Fatalf("6th_smtp class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	assertLogNoPII(t, out.String())
}

func TestOTPMail_AllRecipientsFailCleans(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
	})
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))
	var calls atomic.Int32
	sendOTPMail = func(context.Context, *Services, string, string) error {
		calls.Add(1)
		return errors.New("smtp down")
	}

	_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.11", "email")
	if !isCode(err, http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if calls.Load() != 2 {
		t.Fatalf("smtp calls=%d", calls.Load())
	}
	deadline := time.Now().Add(2 * time.Second)
	for otpRowCount(t, lite) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("otp not cleaned")
		}
		time.Sleep(10 * time.Millisecond)
	}
	assertLogNoPII(t, out.String())
}

func TestOTPMail_PartialSuccessKeepsOTPAndReservation(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
	})
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))
	var mu sync.Mutex
	var n int
	sendOTPMail = func(_ context.Context, _ *Services, email, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n == 1 {
			return nil
		}
		return errors.New("smtp down")
	}

	res, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.12", "email")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)

	var rows int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM otp_requests WHERE request_id=?`, res.RequestID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("otp_kept rows=%d scan_err=%t", rows, err != nil)
	}
	var reserved int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM rate_limit_reservations WHERE scope='otp_phone'`).Scan(&reserved); err != nil || reserved != 1 {
		t.Fatalf("reservation_kept=%d scan_err=%t", reserved, err != nil)
	}
	log := out.String()
	if !strings.Contains(log, "smtp_send") {
		t.Fatalf("check=1 class=smtp_send_marker found=false")
	}
	assertLogNoPII(t, log)
}

func TestOTPMail_ClosedQueueCleans(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))
	_ = s.otpMail()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.StopOTPMail(ctx); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}

	_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.13", "email")
	if !isCode(err, http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if n := otpRowCount(t, lite); n != 0 {
		t.Fatalf("otp rows=%d", n)
	}
	assertLogNoPII(t, out.String())
}

func TestOTPMail_SMTPFailThenMaxUsesFreedSlot(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	rl := ratelimit.NewStore(lite)
	now := time.Now()
	for i := 0; i < 4; i++ {
		if _, ok, err := rl.Reserve(context.Background(), "otp_phone", "79990000000", 15*time.Minute, 5, now); !ok || err != nil {
			t.Fatalf("class=%s", otpErrClass(err))
		}
	}
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})

	sendOTPMail = func(context.Context, *Services, string, string) error { return errors.New("smtp down") }
	if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.14", "email"); !isCode(err, http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE") {
		t.Fatalf("class=%s", otpErrClass(err))
	}

	s.MaxOTP = &mockMaxOTP{}
	if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.14", "max"); err != nil {
		t.Fatalf("max_after_smtp class=%s", otpErrClass(err))
	}
}
