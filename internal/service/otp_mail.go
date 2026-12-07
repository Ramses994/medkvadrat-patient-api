package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
)

const (
	otpMailQueueSize = 100
	otpMailWorkers   = 2
	otpMailTimeout   = 30 * time.Second
)

// otpMailStopWorkerWait is how long StopOTPMail waits for workers after canceling SMTP.
// Tests may shorten it to exercise cleanup-vs-return ordering without multi-second sleeps.
var otpMailStopWorkerWait = 6 * time.Second

var errOTPMailNotQueued = errors.New("otp mail not queued")

// Test hooks: when set, cleanupEmailDelivery blocks until the channel is closed/receives.
var (
	otpCleanupBeforeDelete  <-chan struct{}
	otpCleanupBeforeRelease <-chan struct{}
)

type otpMailRecipient struct {
	email string
	code  string
}

type otpMailJob struct {
	requestID     string
	reservationID int64
	recipients    []otpMailRecipient
	// expiresAt is the code request's expiry; a letter still queued after it is not sent.
	expiresAt time.Time
	state     *mailDeliveryState
	// result receives the delivered count once, after the worker has finished this job.
	// A nil channel keeps shutdown and queue tests from observing the request path.
	result chan int
}

type mailDeliveryState struct {
	mu          sync.Mutex
	delivered   int
	settled     bool // cleanup claimed or finalized (partial success)
	cleanupDone chan struct{}
	finishOnce  sync.Once
}

func (j *otpMailJob) noteDelivered() {
	j.state.mu.Lock()
	defer j.state.mu.Unlock()
	if j.state.settled {
		// Stop already cleaned or finalized this job; ignore a late SMTP success.
		return
	}
	j.state.delivered++
}

func (j *otpMailJob) deliveredCount() int {
	j.state.mu.Lock()
	defer j.state.mu.Unlock()
	return j.state.delivered
}

func (j *otpMailJob) isSettled() bool {
	j.state.mu.Lock()
	defer j.state.mu.Unlock()
	return j.state.settled
}

// claimCleanup is true only when nothing was delivered and cleanup has not started.
// On success it registers an in-flight cleanup on q.cleanupWG (done via finishCleanup).
func (j *otpMailJob) claimCleanup(q *otpMailQueue) bool {
	j.state.mu.Lock()
	defer j.state.mu.Unlock()
	if j.state.settled {
		return false
	}
	if j.state.delivered > 0 {
		j.state.settled = true
		return false
	}
	j.state.settled = true
	j.state.cleanupDone = make(chan struct{})
	q.cleanupWG.Add(1)
	return true
}

func (j *otpMailJob) finishCleanup(q *otpMailQueue) {
	j.state.finishOnce.Do(func() {
		close(j.state.cleanupDone)
		q.cleanupWG.Done()
	})
}

var otpMailNow = time.Now

// otpMailQueue sends login codes after the response, so the answer does not depend on SMTP.
type otpMailQueue struct {
	mu         sync.Mutex
	closed     bool
	jobs       chan *otpMailJob
	active     map[*otpMailJob]struct{}
	workers    sync.WaitGroup
	pending    sync.WaitGroup
	cleanupWG  sync.WaitGroup
	workerCtx  context.Context
	cancelWork context.CancelFunc
}

func (s *Services) otpMail() *otpMailQueue {
	s.mailOnce.Do(func() {
		wctx, cancel := context.WithCancel(context.Background())
		q := &otpMailQueue{
			jobs:       make(chan *otpMailJob, otpMailQueueSize),
			active:     make(map[*otpMailJob]struct{}),
			workerCtx:  wctx,
			cancelWork: cancel,
		}
		for i := 0; i < otpMailWorkers; i++ {
			q.workers.Add(1)
			go func() {
				defer q.workers.Done()
				for job := range q.jobs {
					s.sendQueuedOTPMail(q, q.workerCtx, job)
					q.untrack(job)
					q.pending.Done()
				}
			}()
		}
		s.mailQ = q
	})
	return s.mailQ
}

func (q *otpMailQueue) untrack(job *otpMailJob) {
	q.mu.Lock()
	delete(q.active, job)
	q.mu.Unlock()
}

func (q *otpMailQueue) snapshotActive() []*otpMailJob {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]*otpMailJob, 0, len(q.active))
	for job := range q.active {
		out = append(out, job)
	}
	return out
}

// enqueueOTPMail queues one delivery job for a request. On queue full/stopped returns errOTPMailNotQueued
// without taking a pending slot; the caller must clean up OTP + reservation.
func (s *Services) enqueueOTPMail(job otpMailJob) error {
	q := s.otpMail()
	job.state = &mailDeliveryState{}
	stored := job
	ptr := &stored
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		s.Logger.Error("otp email not queued", "stage", "queue", "code", "stopped", "request_id", job.requestID, "channel", "email")
		return errOTPMailNotQueued
	}
	q.pending.Add(1)
	q.active[ptr] = struct{}{}
	select {
	case q.jobs <- ptr:
		return nil
	default:
		delete(q.active, ptr)
		q.pending.Done()
		s.Logger.Error("otp email not queued", "stage", "queue", "code", "queue_full", "request_id", job.requestID, "channel", "email")
		return errOTPMailNotQueued
	}
}

func (s *Services) sendQueuedOTPMail(q *otpMailQueue, workerCtx context.Context, job *otpMailJob) {
	defer func() {
		if job.result == nil {
			return
		}
		select {
		case job.result <- job.deliveredCount():
		default:
		}
	}()
	if job.isSettled() {
		return
	}
	for _, r := range job.recipients {
		if workerCtx.Err() != nil {
			break
		}
		if !otpMailNow().Before(job.expiresAt) {
			s.Logger.Warn("otp email skipped", "stage", "queue", "reason", "expired", "request_id", job.requestID, "channel", "email")
			break
		}
		ctx, cancel := context.WithTimeout(workerCtx, otpMailTimeout)
		err := sendOTPMail(ctx, s, r.email, r.code)
		cancel()
		if err != nil {
			s.Logger.Error("otp email send failed", "stage", "smtp_send", "code", otp.SMTPErrorCode(err), "request_id", job.requestID, "channel", "email")
			continue
		}
		job.noteDelivered()
	}
	s.runJobCleanup(q, job)
}

// cleanupEmailDelivery removes the OTP row and releases its issued-code reservation (idempotent).
func (s *Services) cleanupEmailDelivery(parent context.Context, requestID string, reservationID int64) {
	if otpCleanupBeforeDelete != nil {
		<-otpCleanupBeforeDelete
	}
	s.deleteOTPRequestBestEffort(parent, requestID, otpChannelEmail)
	if otpCleanupBeforeRelease != nil {
		<-otpCleanupBeforeRelease
	}
	s.releaseReservationBestEffort(parent, reservationID, otpChannelEmail, requestID)
}

func (s *Services) runJobCleanup(q *otpMailQueue, job *otpMailJob) {
	if !job.claimCleanup(q) {
		return
	}
	defer job.finishCleanup(q)
	s.cleanupEmailDelivery(context.Background(), job.requestID, job.reservationID)
}

func (s *Services) cleanupUndeliveredJobs(q *otpMailQueue, jobs []*otpMailJob) {
	for _, job := range jobs {
		s.runJobCleanup(q, job)
	}
}

// StopOTPMail stops intake, cancels in-flight SMTP when the deadline hits, drains undelivered
// jobs, and waits until every claimed Delete/Release finishes before returning
// (callers close SQLite after this).
func (s *Services) StopOTPMail(ctx context.Context) error {
	q := s.otpMail()
	q.mu.Lock()
	firstStop := !q.closed
	if firstStop {
		q.closed = true
		close(q.jobs)
	}
	q.mu.Unlock()
	if !firstStop {
		waitWorkers(q, ctx)
		s.cleanupUndeliveredJobs(q, q.snapshotActive())
		q.cleanupWG.Wait()
		return ctx.Err()
	}

	done := make(chan struct{})
	go func() {
		q.workers.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.cleanupUndeliveredJobs(q, q.snapshotActive())
		q.cleanupWG.Wait()
		return nil
	case <-ctx.Done():
	}

	// Interrupt SMTP / skip further recipients; leave a cleanup budget before SQLite close.
	q.cancelWork()
	select {
	case <-done:
	case <-time.After(otpMailStopWorkerWait):
		s.Logger.Error("otp email workers did not finish", "channel", "email")
	}
	// Claim any jobs still tracked (queued or in-flight with deliveredCount==0).
	s.cleanupUndeliveredJobs(q, q.snapshotActive())
	// Wait for cleanups already claimed by workers (and those started above).
	q.cleanupWG.Wait()
	return ctx.Err()
}

func waitWorkers(q *otpMailQueue, ctx context.Context) {
	done := make(chan struct{})
	go func() {
		q.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		q.cancelWork()
		select {
		case <-done:
		case <-time.After(otpMailStopWorkerWait):
		}
	}
}
