package config

import "testing"

func TestWhitelistRequired(t *testing.T) {
	trueV, falseV := true, false
	cases := []struct {
		name string
		cfg  AuthConfig
		want bool
	}{
		{name: "pilot always", cfg: AuthConfig{Mode: "pilot"}, want: true},
		{name: "prod empty auto", cfg: AuthConfig{Mode: "prod"}, want: false},
		{name: "prod nonempty auto", cfg: AuthConfig{Mode: "prod", PilotWhitelist: []string{"7999"}}, want: true},
		{name: "prod enforce true empty list", cfg: AuthConfig{Mode: "prod", EnforceWhitelist: &trueV}, want: true},
		{name: "prod enforce false with list", cfg: AuthConfig{Mode: "prod", EnforceWhitelist: &falseV, PilotWhitelist: []string{"7999"}}, want: false},
		{name: "dev with list auto", cfg: AuthConfig{Mode: "dev", PilotWhitelist: []string{"7999"}}, want: true},
	}
	for _, tc := range cases {
		if got := tc.cfg.WhitelistRequired(); got != tc.want {
			t.Fatalf("%s: got=%v want=%v", tc.name, got, tc.want)
		}
	}
}

func TestLoad_OTPRateDefaultsAndEnforceWhitelist(t *testing.T) {
	for _, kv := range [][2]string{
		{"ENV", "dev"}, {"DB_SERVER", "db"}, {"DB_NAME", "db"}, {"DB_USER", "u"}, {"DB_PASSWORD", "p"},
		{"API_PORT", ":8080"}, {"AUTH_MODE", "dev"},
		{"OTP_RATE_WINDOW_SECONDS", ""}, {"OTP_RATE_PHONE_LIMIT", ""}, {"OTP_RATE_MAX_ATTEMPT_LIMIT", ""},
		{"AUTH_ENFORCE_WHITELIST", ""},
	} {
		t.Setenv(kv[0], kv[1])
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OTP.RateWindowSeconds != 900 || cfg.OTP.RatePhoneLimit != 5 || cfg.OTP.RateMaxAttemptLimit != 20 {
		t.Fatalf("otp defaults=%+v", cfg.OTP)
	}
	if cfg.Auth.EnforceWhitelist != nil {
		t.Fatalf("unset AUTH_ENFORCE_WHITELIST must stay nil, got=%v", *cfg.Auth.EnforceWhitelist)
	}
	t.Setenv("AUTH_ENFORCE_WHITELIST", "true")
	cfg, err = Load()
	if err != nil || cfg.Auth.EnforceWhitelist == nil || !*cfg.Auth.EnforceWhitelist {
		t.Fatalf("enforce true: %+v err=%v", cfg.Auth.EnforceWhitelist, err)
	}
}
