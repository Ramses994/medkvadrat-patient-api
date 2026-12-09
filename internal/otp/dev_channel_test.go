package otp

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestDevChannel_DoesNotLogCodeOrAddress(t *testing.T) {
	var buf bytes.Buffer
	err := (DevChannel{Logger: slog.New(slog.NewTextHandler(&buf, nil))}).Send(
		context.Background(),
		Patient{PatientID: 11, MaskedEmail: "c***@example.test"},
		"654321",
	)
	if err != nil {
		t.Fatal(err)
	}
	logText := buf.String()
	for _, leak := range []string{"654321", "c***@example.test", "example.test"} {
		if strings.Contains(logText, leak) {
			t.Fatalf("leak %q log=%s", leak, logText)
		}
	}
	if !strings.Contains(logText, "dev_send") {
		t.Fatalf("log %s", logText)
	}
}
