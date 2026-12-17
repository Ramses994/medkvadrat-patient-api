package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/ratelimit"
)

func TestStopOTPMail_WaitsInFlightCleanupBeforeReturn(t *testing.T) {
	s, lite, _ := otpService(t, nil)
	lite.SetMaxOpenConns(1)
	_, _ = lite.Exec(`PRAGMA busy_timeout=5000`)

	prevWait := otpMailStopWorkerWait
	otpMailStopWorkerWait = 30 * time.Millisecond
	t.Cleanup(func() {
		otpMailStopWorkerWait = prevWait
		otpCleanupBeforeDelete = nil
		otpCleanupBeforeRelease = nil
	})

	id, resID := seedMailJob(t, s, "79990000006")
	deleteGate := make(chan struct{})
	releaseGate := make(chan struct{})
	otpCleanupBeforeDelete = deleteGate
	otpCleanupBeforeRelease = releaseGate

	sendOTPMail = func(context.Context, *Services, string, string) error {
		return errors.New("smtp down")
	}
	if err := s.enqueueOTPMail(otpMailJob{
		requestID: id, reservationID: resID,
		recipients: []otpMailRecipient{{email: "a@example.com", code: "111111"}},
		expiresAt:  time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}

	// Wait until the worker has claimed cleanup and is blocked before Delete.
	deadline := time.Now().Add(2 * time.Second)
	for {
		claimed := false
		for _, job := range s.otpMail().snapshotActive() {
			if job.isSettled() {
				claimed = true
				break
			}
		}
		if claimed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not claim cleanup")
		}
		time.Sleep(5 * time.Millisecond)
	}

	stopDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
		defer cancel()
		stopDone <- s.StopOTPMail(ctx)
	}()

	// Worker-wait window expires while Delete/Release are still gated — Stop must not return.
	select {
	case err := <-stopDone:
		t.Fatalf("stop_early class=%s", otpErrClass(err))
	case <-time.After(80 * time.Millisecond):
	}

	close(deleteGate)
	select {
	case err := <-stopDone:
		t.Fatalf("stop_before_release class=%s", otpErrClass(err))
	case <-time.After(40 * time.Millisecond):
	}
	close(releaseGate)

	select {
	case err := <-stopDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("class=%s", otpErrClass(err))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StopOTPMail did not return after cleanup finished")
	}

	if countOTP(t, s, id) != 0 || countRes(t, s, resID) != 0 {
		t.Fatalf("cleanup incomplete before Stop return: otp=%d res=%d", countOTP(t, s, id), countRes(t, s, resID))
	}
	if err := lite.Close(); err != nil {
		t.Fatalf("sqlite_close class=%s", otpErrClass(err))
	}
}

func seedMailJob(t *testing.T, s *Services, phone string) (string, int64) {
	t.Helper()
	reqID, err := s.createOTPRequest(context.Background(), phone, []otp.AddressGroup{{
		CodeHash: "h",
	}}, time.Now().Add(time.Hour), false, "email")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	id, ok, err := ratelimit.NewStore(s.SQLite).Reserve(context.Background(), "otp_phone", phone, 15*time.Minute, 5, time.Now())
	if err != nil || !ok {
		t.Fatalf("reserve ok=%t class=%s", ok, otpErrClass(err))
	}
	return reqID, id
}

func countOTP(t *testing.T, s *Services, reqID string) int {
	t.Helper()
	var n int
	if err := s.SQLite.QueryRow(`SELECT COUNT(*) FROM otp_requests WHERE request_id=?`, reqID).Scan(&n); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	return n
}

func countRes(t *testing.T, s *Services, id int64) int {
	t.Helper()
	var n int
	if err := s.SQLite.QueryRow(`SELECT COUNT(*) FROM rate_limit_reservations WHERE id=?`, id).Scan(&n); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	return n
}

func TestStopOTPMail_DeadlineCleansUndelivered(t *testing.T) {
	s, lite, _ := otpService(t, nil)
	lite.SetMaxOpenConns(1)
	_, _ = lite.Exec(`PRAGMA busy_timeout=5000`)

	id1, res1 := seedMailJob(t, s, "79990000001")
	id2, res2 := seedMailJob(t, s, "79990000002")

	entered := make(chan struct{}, 2)
	sendOTPMail = func(ctx context.Context, _ *Services, _, _ string) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	if err := s.enqueueOTPMail(otpMailJob{
		requestID: id1, reservationID: res1,
		recipients: []otpMailRecipient{{email: "a@example.com", code: "111111"}},
		expiresAt:  time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if err := s.enqueueOTPMail(otpMailJob{
		requestID: id2, reservationID: res2,
		recipients: []otpMailRecipient{{email: "b@example.com", code: "222222"}},
		expiresAt:  time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("smtp did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := s.StopOTPMail(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if countOTP(t, s, id1) != 0 || countOTP(t, s, id2) != 0 {
		t.Fatalf("otp left %d %d", countOTP(t, s, id1), countOTP(t, s, id2))
	}
	if countRes(t, s, res1) != 0 || countRes(t, s, res2) != 0 {
		t.Fatalf("reservations left")
	}
}

func TestStopOTPMail_PartialSuccessKeepsReservation(t *testing.T) {
	s, lite, _ := otpService(t, nil)
	lite.SetMaxOpenConns(1)
	id, res := seedMailJob(t, s, "79990000003")
	second := make(chan struct{}, 1)
	sendOTPMail = func(ctx context.Context, _ *Services, email, _ string) error {
		if email == "second@example.com" {
			second <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	if err := s.enqueueOTPMail(otpMailJob{
		requestID: id, reservationID: res,
		recipients: []otpMailRecipient{
			{email: "first@example.com", code: "111111"},
			{email: "second@example.com", code: "222222"},
		},
		expiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Fatal("second recipient did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := s.StopOTPMail(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if countOTP(t, s, id) != 1 || countRes(t, s, res) != 1 {
		t.Fatalf("partial delivery must keep otp=%d res=%d", countOTP(t, s, id), countRes(t, s, res))
	}
}

func TestOTPMail_ExpiryBetweenRecipientsFirstFails(t *testing.T) {
	s, lite, _ := otpService(t, nil)
	lite.SetMaxOpenConns(1)
	id, res := seedMailJob(t, s, "79990000004")
	start := time.Now()
	var off atomic.Int64
	otpMailNow = func() time.Time { return start.Add(time.Duration(off.Load())) }
	t.Cleanup(func() { otpMailNow = time.Now })
	var calls int
	sendOTPMail = func(context.Context, *Services, string, string) error {
		calls++
		off.Store(int64(time.Hour))
		return errors.New("smtp down")
	}
	if err := s.enqueueOTPMail(otpMailJob{
		requestID: id, reservationID: res,
		recipients: []otpMailRecipient{
			{email: "a@example.com", code: "111111"},
			{email: "b@example.com", code: "222222"},
		},
		expiresAt: start.Add(time.Minute),
	}); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if calls != 1 {
		t.Fatalf("smtp calls=%d", calls)
	}
	if countOTP(t, s, id) != 0 || countRes(t, s, res) != 0 {
		t.Fatal("expected cleanup after zero deliveries")
	}
}

func TestOTPMail_ExpiryBetweenRecipientsFirstOK(t *testing.T) {
	s, lite, _ := otpService(t, nil)
	lite.SetMaxOpenConns(1)
	id, res := seedMailJob(t, s, "79990000005")
	start := time.Now()
	var off atomic.Int64
	otpMailNow = func() time.Time { return start.Add(time.Duration(off.Load())) }
	t.Cleanup(func() { otpMailNow = time.Now })
	var calls int
	sendOTPMail = func(context.Context, *Services, string, string) error {
		calls++
		off.Store(int64(time.Hour))
		return nil
	}
	if err := s.enqueueOTPMail(otpMailJob{
		requestID: id, reservationID: res,
		recipients: []otpMailRecipient{
			{email: "a@example.com", code: "111111"},
			{email: "b@example.com", code: "222222"},
		},
		expiresAt: start.Add(time.Minute),
	}); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if calls != 1 {
		t.Fatalf("smtp calls=%d", calls)
	}
	if countOTP(t, s, id) != 1 || countRes(t, s, res) != 1 {
		t.Fatal("first success must keep otp and reservation")
	}
}
