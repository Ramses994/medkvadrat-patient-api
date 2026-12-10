package config

import "testing"

func TestNormalizeSMTPTLS(t *testing.T) {
	cases := map[string]string{
		"":          "starttls",
		"none":      "none",
		"off":       "none",
		"STARTTLS":  "starttls",
		"start_tls": "starttls",
		"tls":       "tls",
		"ssl":       "tls",
	}
	for in, want := range cases {
		if got := normalizeSMTPTLS(in); got != want {
			t.Fatalf("in=%q got=%q want=%q", in, got, want)
		}
	}
}
