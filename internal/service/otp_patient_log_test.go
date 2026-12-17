package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
)

const otpStoreMarker = "otp-store-marker-9c2e"

func TestOTP_PatientQueryLogHasNoRaw(t *testing.T) {
	for _, channel := range []string{"", "max"} {
		t.Run(channelName(channel), func(t *testing.T) {
			s, _, _, mock := otpServiceMock(t, nil)
			var buf bytes.Buffer
			s.Logger = slog.New(slog.NewTextHandler(&buf, nil))
			mock.ExpectQuery("PATIENTS").WillReturnError(errors.New("mssql: " + otpStoreMarker + " phone 79991112233 hidden@example.test"))
			_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", channel)
			if !isCode(err, http.StatusBadGateway, "INTERNAL") {
				t.Fatalf("class=%s", otpErrClass(err))
			}
			logText := buf.String()
			for _, leak := range []string{otpStoreMarker, "79991112233", "79990000000", "hidden@example.test", "mssql"} {
				if strings.Contains(logText, leak) {
					t.Fatalf("leak %q log=%s", leak, logText)
				}
			}
			if !strings.Contains(logText, "patient_read") {
				t.Fatalf("log %s", logText)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("class=%s", otpErrClass(err))
			}
		})
	}
}

func TestOTP_StoreFailureLogHasNoRaw(t *testing.T) {
	s, lite, _, _ := otpServiceMock(t, nil)
	var buf bytes.Buffer
	s.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	if err := lite.Close(); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	_, err := s.createOTPRequest(context.Background(), "79990000000", nil, time.Now().Add(time.Minute), false, "email")
	if err == nil {
		t.Fatal("expected insert error")
	}
	logText := buf.String()
	for _, leak := range []string{"79990000000", "closed", "sql:"} {
		if strings.Contains(logText, leak) {
			t.Fatalf("leak %q log=%s", leak, logText)
		}
	}
	if !strings.Contains(logText, "otp_store") {
		t.Fatalf("log %s", logText)
	}
}

func TestOTP_AttemptFailureLogHasNoRaw(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{{id: 11, pochta: "card@example.test"}})
	s.Config.Auth.Mode = "dev"
	var buf bytes.Buffer
	s.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	code := sent["card@example.test"]
	if code == "" {
		t.Fatal("dev channel must capture the code")
	}
	prev := spendOTPAttempt
	spendOTPAttempt = func(*otp.Repo, context.Context, string) (bool, error) {
		return false, errors.New("attempt-marker-9c2e 654321 hidden@example.test")
	}
	t.Cleanup(func() { spendOTPAttempt = prev })
	_, _ = s.OTPVerify(context.Background(), res.RequestID, code)
	logText := buf.String()
	for _, leak := range []string{"attempt-marker-9c2e", "654321", "hidden@example.test", code, "card@example.test"} {
		if leak != "" && strings.Contains(logText, leak) {
			t.Fatalf("leak %q log=%s", leak, logText)
		}
	}
	if !strings.Contains(logText, "otp_store") {
		t.Fatalf("log %s", logText)
	}
}

func channelName(channel string) string {
	if channel == "" {
		return "email"
	}
	return channel
}
