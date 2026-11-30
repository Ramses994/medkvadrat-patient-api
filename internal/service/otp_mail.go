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

var errOTPMailNotQueued = errors.New("otp mail not queued")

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
}

var otpMailNow = time.Now

// otpMailQueue sends login codes after the response, so the answer does not depend on SMTP.
type otpMailQueue struct {
	mu      sync.Mutex
	closed  bool
	jobs    chan otpMailJob
	workers sync.WaitGroup
	pending sync.WaitGroup
}

func (s *Services) otpMail() *otpMailQueue {
	s.mailOnce.Do(func() {
		q := &otpMailQueue{jobs: make(chan otpMailJob, otpMailQueueSize)}
		for i := 0; i < otpMailWorkers; i++ {
			q.workers.Add(1)
			go func() {
				defer q.workers.Done()
				for job := range q.jobs {
					s.sendQueuedOTPMail(job)
					q.pending.Done()
				}
			}()
		}
		s.mailQ = q
	})
	return s.mailQ
}

// enqueueOTPMail queues one delivery job for a request. On queue full/stopped returns errOTPMailNotQueued
// without taking a pending slot; the caller must clean up OTP + reservation.
func (s *Services) enqueueOTPMail(job otpMailJob) error {
	q := s.otpMail()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		s.Logger.Error("otp email not queued", "stage", "queue", "code", "stopped", "request_id", job.requestID, "channel", "email")
		return errOTPMailNotQueued
	}
	q.pending.Add(1)
	select {
	case q.jobs <- job:
		return nil
	default:
		q.pending.Done()
		s.Logger.Error("otp email not queued", "stage", "queue", "code", "queue_full", "request_id", job.requestID, "channel", "email")
		return errOTPMailNotQueued
	}
}

func (s *Services) sendQueuedOTPMail(job otpMailJob) {
	if !otpMailNow().Before(job.expiresAt) {
		s.Logger.Warn("otp email skipped", "stage", "queue", "reason", "expired", "request_id", job.requestID, "channel", "email")
		s.cleanupEmailDelivery(context.Background(), job.requestID, job.reservationID)
		return
	}
	deliveredCount := 0
	for _, r := range job.recipients {
		ctx, cancel := context.WithTimeout(context.Background(), otpMailTimeout)
		err := sendOTPMail(ctx, s, r.email, r.code)
		cancel()
		if err != nil {
			s.Logger.Error("otp email send failed", "stage", "smtp_send", "code", otp.SMTPErrorCode(err), "request_id", job.requestID, "channel", "email")
			continue
		}
		deliveredCount++
	}
	if deliveredCount == 0 {
		s.cleanupEmailDelivery(context.Background(), job.requestID, job.reservationID)
	}
}

// cleanupEmailDelivery removes the OTP row and releases its issued-code reservation (idempotent).
func (s *Services) cleanupEmailDelivery(parent context.Context, requestID string, reservationID int64) {
	s.deleteOTPRequestBestEffort(parent, requestID, otpChannelEmail)
	s.releaseReservationBestEffort(parent, reservationID, otpChannelEmail, requestID)
}

// StopOTPMail stops taking letters and waits for the queued ones until ctx ends.
func (s *Services) StopOTPMail(ctx context.Context) error {
	q := s.otpMail()
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.jobs)
	}
	q.mu.Unlock()
	done := make(chan struct{})
	go func() {
		q.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
