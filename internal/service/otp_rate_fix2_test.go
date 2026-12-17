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

	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/ratelimit"
)

type failReserveGate struct {
	inner       *ratelimit.Store
	failReserve bool
	failAllow   bool
}

func (f *failReserveGate) Allow(ctx context.Context, scope, key string, window time.Duration, limit int, now time.Time) (bool, error) {
	if f.failAllow {
		return false, errors.New("rate allow disk")
	}
	return f.inner.Allow(ctx, scope, key, window, limit, now)
}

func (f *failReserveGate) Reserve(ctx context.Context, scope, key string, window time.Duration, limit int, now time.Time) (int64, bool, error) {
	if f.failReserve {
		return 0, false, errors.New("rate reserve disk")
	}
	return f.inner.Reserve(ctx, scope, key, window, limit, now)
}

func (f *failReserveGate) Release(ctx context.Context, reservationID int64) error {
	return f.inner.Release(ctx, reservationID)
}

func TestOTP_Max_IPBudgetDoesNotBlockEmail(t *testing.T) {
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RateIPLimit = 10
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateWindowSeconds = 900
	s.Config.OTP.RateMaxAttemptLimit = 50
	lite.SetMaxOpenConns(1)
	_, _ = lite.Exec(`PRAGMA busy_timeout=5000`)

	for i := 0; i < 11; i++ {
		expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	}
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrNotLinked}
	for i := 0; i < 10; i++ {
		if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.2", "max"); !isCode(err, http.StatusNotFound, "MAX_NOT_LINKED") {
			t.Fatalf("max #%d class=%s", i, otpErrClass(err))
		}
	}
	res, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.2", "email")
	if err != nil {
		t.Fatalf("email_after_max class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if res.Delivery != "email" || sent["a@example.com"] == "" {
		t.Fatalf("delivery_ok=%t sent_n=%d", res.Delivery != "", len(sent))
	}
}

type reserveHookGate struct {
	inner    *ratelimit.Store
	afterOK  chan struct{}
	reserveN atomic.Int32
}

func (g *reserveHookGate) Allow(ctx context.Context, scope, key string, window time.Duration, limit int, now time.Time) (bool, error) {
	return g.inner.Allow(ctx, scope, key, window, limit, now)
}

func (g *reserveHookGate) Reserve(ctx context.Context, scope, key string, window time.Duration, limit int, now time.Time) (int64, bool, error) {
	id, ok, err := g.inner.Reserve(ctx, scope, key, window, limit, now)
	g.reserveN.Add(1)
	if ok && g.afterOK != nil {
		select {
		case g.afterOK <- struct{}{}:
		default:
		}
	}
	return id, ok, err
}

func (g *reserveHookGate) Release(ctx context.Context, reservationID int64) error {
	return g.inner.Release(ctx, reservationID)
}

func TestOTP_Max_ParallelReserveRace(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	sqlMock.MatchExpectationsInOrder(false)
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateWindowSeconds = 900
	s.Config.OTP.RateIPLimit = 100
	s.Config.OTP.RateMaxAttemptLimit = 50
	_, _ = lite.Exec(`PRAGMA busy_timeout=5000`)
	lite.SetMaxOpenConns(4)

	rl := ratelimit.NewStore(lite)
	now := time.Now()
	for i := 0; i < 4; i++ {
		if _, ok, err := rl.Reserve(context.Background(), "otp_phone", "79990000000", 15*time.Minute, 5, now); err != nil || !ok {
			t.Fatalf("seed #%d ok=%t class=%s", i, ok, otpErrClass(err))
		}
	}
	for i := 0; i < 4; i++ {
		expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	}

	afterReserve := make(chan struct{}, 1)
	gate := &reserveHookGate{inner: rl, afterOK: afterReserve}
	s.RateGate = gate

	started := make(chan struct{})
	releaseDeliver := make(chan struct{})
	mock := &mockMaxOTP{blockStart: started, blockUntil: releaseDeliver}
	s.MaxOTP = mock

	var wg sync.WaitGroup
	var okN, limitedN atomic.Int32
	errCh := make(chan error, 2)

	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.3", "max")
		if err == nil {
			okN.Add(1)
			return
		}
		errCh <- err
	}()

	select {
	case <-afterReserve:
	case <-time.After(3 * time.Second):
		t.Fatal("first reserve did not complete")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first deliver did not start")
	}
	if mock.callCount() != 1 {
		close(releaseDeliver)
		wg.Wait()
		t.Fatalf("max-bot calls=%d want 1 after first reserve", mock.callCount())
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.3", "max")
		if isCode(err, http.StatusTooManyRequests, "RATE_LIMITED") {
			limitedN.Add(1)
			return
		}
		if err == nil {
			okN.Add(1)
			return
		}
		errCh <- err
	}()

	deadline := time.Now().Add(3 * time.Second)
	for limitedN.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if limitedN.Load() != 1 {
		close(releaseDeliver)
		wg.Wait()
		t.Fatalf("second request want RATE_LIMITED before max-bot, limited=%d ok=%d calls=%d reserves=%d",
			limitedN.Load(), okN.Load(), mock.callCount(), gate.reserveN.Load())
	}
	if mock.callCount() != 1 {
		close(releaseDeliver)
		wg.Wait()
		t.Fatalf("max-bot must be called once, calls=%d", mock.callCount())
	}

	close(releaseDeliver)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("unexpected class=%s", otpErrClass(err))
	}
	if okN.Load() != 1 || limitedN.Load() != 1 || mock.callCount() != 1 {
		t.Fatalf("ok=%d limited=%d calls=%d", okN.Load(), limitedN.Load(), mock.callCount())
	}
}

func TestOTP_Max_ReleaseOnDeliveryFailureFreesSlot(t *testing.T) {
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateWindowSeconds = 900
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	rl := ratelimit.NewStore(lite)
	now := time.Now()
	for i := 0; i < 4; i++ {
		if _, ok, err := rl.Reserve(context.Background(), "otp_phone", "79990000000", 15*time.Minute, 5, now); err != nil || !ok {
			t.Fatalf("seed #%d", i)
		}
	}
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrUnavailable}

	_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.4", "max")
	if !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	var n int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM otp_requests`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("otp_rows=%d scan_err=%t", n, err != nil)
	}
	res, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.4", "email")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if res.Delivery != "email" || sent["a@example.com"] == "" {
		t.Fatalf("5th_slot delivery=%s sent_n=%d", res.Delivery, len(sent))
	}
}

func TestOTP_RateStoreFailClosed(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	s.Config.Auth.Mode = "prod"
	s.MaxOTP = &mockMaxOTP{}
	s.RateGate = &failReserveGate{inner: ratelimit.NewStore(lite), failReserve: true}

	_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.5", "max")
	if !isCode(err, http.StatusInternalServerError, "INTERNAL") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if s.MaxOTP.(*mockMaxOTP).callCount() != 0 {
		t.Fatal("must not call max-bot when reserve fails")
	}
	var n int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM otp_requests`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("otp_rows=%d scan_err=%t", n, err != nil)
	}

	s.RateGate = &failReserveGate{inner: ratelimit.NewStore(lite), failAllow: true}
	_, err = s.OTPRequest(context.Background(), "79990000000", "10.0.0.6", "email")
	if !isCode(err, http.StatusInternalServerError, "INTERNAL") {
		t.Fatalf("email_allow class=%s", otpErrClass(err))
	}
}

func TestOTP_RateStoreErrorHidesSecrets(t *testing.T) {
	s, _, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	s.Config.Auth.Mode = "prod"
	const secret = "patient@secret.test code 654321"
	s.RateGate = leakyReserveGate{secret: secret}
	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))

	_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.7", "email")
	if !isCode(err, http.StatusInternalServerError, "INTERNAL") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if strings.Contains(err.Error(), "secret.test") || strings.Contains(err.Error(), "654321") {
		t.Fatalf("store_err_repeat class=%s", otpErrClass(err))
	}
	log := out.String()
	secretLeak := strings.Contains(log, "secret.test") || strings.Contains(log, "654321")
	hasClass := strings.Contains(log, "class=rate_store")
	if secretLeak || !hasClass {
		t.Fatalf("check=1 class=rate_store_log secret_leak=%t has_class=%t", secretLeak, hasClass)
	}
}

type leakyReserveGate struct {
	secret string
}

func (leakyReserveGate) Allow(context.Context, string, string, time.Duration, int, time.Time) (bool, error) {
	return true, nil
}

func (g leakyReserveGate) Reserve(context.Context, string, string, time.Duration, int, time.Time) (int64, bool, error) {
	return 0, false, errors.New("store " + g.secret)
}

func (leakyReserveGate) Release(context.Context, int64) error { return nil }
