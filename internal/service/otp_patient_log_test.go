package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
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
				t.Fatalf("err=%v", err)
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
				t.Fatal(err)
			}
		})
	}
}

func channelName(channel string) string {
	if channel == "" {
		return "email"
	}
	return channel
}
