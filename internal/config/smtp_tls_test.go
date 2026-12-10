package config

import "testing"

func TestNormalizeSMTPTLS(t *testing.T) {
	cases := map[string]string{
		"":          "starttls",
		"starttls":  "starttls",
		"none":      "none",
		"off":       "none",
		"STARTTLS":  "starttls",
		"start_tls": "starttls",
		"tls":       "tls",
		"ssl":       "tls",
	}
	for in, want := range cases {
		got, err := normalizeSMTPTLS(in)
		if err != nil || got != want {
			t.Fatalf("in=%q got=%q err=%v want=%q", in, got, err, want)
		}
	}
}

func TestNormalizeSMTPTLS_RejectsUnknown(t *testing.T) {
	if _, err := normalizeSMTPTLS("garbage"); err == nil {
		t.Fatal("expected error")
	}
	if _, err := normalizeSMTPTLS("starttls-ish"); err == nil {
		t.Fatal("expected error")
	}
}
