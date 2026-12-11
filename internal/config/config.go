package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

type Config struct {
	Env          string
	LogLevel     string
	APIToken     string
	PollInterval time.Duration
	// CancelMinHoursBefore defines the minimum time before appointment start
	// when patient cancellation is allowed.
	CancelMinHoursBefore int

	MedialogWriteEnabled       bool
	MedialogWriteAllowPatients []int64
	MedialogWriteAllowPlSubj   []int64
	MotconsuPollEnabled        bool
	CORSAllowedOrigins         []string
	WaitlistExamIDs            []int64
	BookingPairs               []BookingPair
	SlotTokenSecret            string
	BookingMinHoursAhead       int
	BookingMaxDays             int
	BookingMaxFuture           int
	LKAuthorMedecinsID         int64
	LKAuthorMeddepID           int64
	MedialogRWTimeout          time.Duration
	DashboardMedialogTimeout   time.Duration
	WaitlistMisDaysBack        int
	WaitlistMisDaysAhead       int

	HTTP      HTTPConfig
	MSSQL     MSSQLConfig
	Auth      AuthConfig
	OTP       OTPConfig
	JWT       JWTConfig
	SMTP      SMTPConfig
	SQLite    SQLiteConfig
	Dashboard DashboardConfig

	// Max bot internal OTP delivery (channel=max). Empty URL/token disables MAX OTP.
	MaxBotInternalURL string
	BotInternalToken  string

	// Bot pilot allowlists from .env (same vars as max-bot; used for from_env merge in dashboard).
	BotLinkAllowlistPatients  []int64
	BotLinkAllowAll           bool
	ReminderAllowlistPatients []int64
}

// BookingPair is one pilot line and exam (LK_BOOKING_PAIRS).
type BookingPair struct {
	PlSubjID int64
	PlExamID int64
}

type DashboardConfig struct {
	Password     string
	AdminLogin   string
	Secret       string
	SessionTTL   time.Duration
	CookieSecure bool
	AllowedCIDRs []string
}

type HTTPConfig struct {
	ListenAddr string
}

type MSSQLConfig struct {
	Server     string
	Port       string
	Database   string
	User       string
	Password   string
	RWUser     string
	RWPassword string
	AppName    string

	Encrypt                string
	TrustServerCertificate bool
}

type SQLiteConfig struct {
	Path string
}

type AuthConfig struct {
	Mode           string // dev | pilot | prod
	PilotWhitelist []string
	PilotCode      string
	// EnforceWhitelist: nil = auto (pilot mode or non-empty whitelist), true/false = explicit.
	EnforceWhitelist *bool
	// Web cabinet session (X-LK-Client: web): refresh token in the lk_refresh cookie.
	CookieSecure  bool
	WebRefreshTTL time.Duration
	WebIdleMin    time.Duration
	// WebOrigins is the allowlist for Origin on web auth routes (LK_WEB_ORIGINS).
	WebOrigins []string
}

type OTPConfig struct {
	TTLSeconds        int
	HMACSecret        string
	RateWindowSeconds int
	RatePhoneLimit    int
	RateIPLimit       int
	// RateMaxAttemptLimit caps channel=max tries (including failures) per phone/window.
	RateMaxAttemptLimit int
}

type JWTConfig struct {
	Secret         string
	AccessTTLMin   int
	RefreshTTLDays int
	Issuer         string
}

type SMTPConfig struct {
	Host      string
	Port      int
	User      string
	Password  string
	FromName  string
	FromEmail string
	TLSMode   string // starttls|tls|none
}

func Load() (Config, error) {
	// Local dev convenience. In containers env is expected to be injected.
	_ = godotenv.Load()

	cfg := Config{
		Env:                        strings.TrimSpace(getEnv("ENV", "dev")),
		LogLevel:                   strings.TrimSpace(getEnv("LOG_LEVEL", "info")),
		APIToken:                   strings.TrimSpace(os.Getenv("API_TOKEN")),
		PollInterval:               mustDuration(getEnv("POLL_INTERVAL", "5s")),
		CancelMinHoursBefore:       mustInt(getEnv("CANCEL_MIN_HOURS_BEFORE", "24"), 24),
		MedialogWriteEnabled:       mustBool(getEnv("MEDIALOG_WRITE_ENABLED", "false")),
		MedialogWriteAllowPatients: mustInt64CSV(os.Getenv("MEDIALOG_WRITE_ALLOW_PATIENTS")),
		MedialogWriteAllowPlSubj:   mustInt64CSV(os.Getenv("MEDIALOG_WRITE_ALLOW_PL_SUBJ")),
		MotconsuPollEnabled:        mustBool(getEnv("MOTCONSU_POLL_ENABLED", "false")),
		CORSAllowedOrigins:         splitCSV(getEnv("CORS_ALLOWED_ORIGINS", "")),
		WaitlistExamIDs:            mustInt64CSV(os.Getenv("WAITLIST_EXAM_IDS")),
		BookingPairs:               ParseBookingPairs(os.Getenv("LK_BOOKING_PAIRS")),
		SlotTokenSecret:            os.Getenv("SLOT_TOKEN_SECRET"),
		BookingMinHoursAhead:       positiveOr(mustInt(getEnv("BOOKING_MIN_HOURS_AHEAD", "2"), 2), 2),
		BookingMaxDays:             positiveOr(mustInt(getEnv("BOOKING_MAX_DAYS", "14"), 14), 14),
		BookingMaxFuture:           positiveOr(mustInt(getEnv("BOOKING_MAX_FUTURE_PER_PATIENT", "3"), 3), 3),
		LKAuthorMedecinsID:         authorMedecinsID(),
		LKAuthorMeddepID:           authorMeddepID(),
		MedialogRWTimeout:          time.Duration(positiveOr(mustInt(getEnv("MEDIALOG_RW_TIMEOUT_SECONDS", "30"), 30), 30)) * time.Second,
		DashboardMedialogTimeout:   time.Duration(positiveOr(mustInt(getEnv("DASHBOARD_MEDIALOG_TIMEOUT_SECONDS", "15"), 15), 15)) * time.Second,
		WaitlistMisDaysBack:        mustInt(getEnv("WAITLIST_MIS_DAYS_BACK", "7"), 7),
		WaitlistMisDaysAhead:       mustInt(getEnv("WAITLIST_MIS_DAYS_AHEAD", "60"), 60),
		HTTP: HTTPConfig{
			ListenAddr: strings.TrimSpace(getEnv("API_PORT", ":8080")),
		},
		SQLite: SQLiteConfig{
			// GATEWAY_DB_PATH is preferred in Docker (/app/data/gateway.db); SQLITE_PATH is the legacy name.
			Path: firstNonEmpty(
				strings.TrimSpace(os.Getenv("GATEWAY_DB_PATH")),
				strings.TrimSpace(getEnv("SQLITE_PATH", "./gateway.db")),
			),
		},
		MSSQL: MSSQLConfig{
			Server:     strings.TrimSpace(os.Getenv("DB_SERVER")),
			Port:       strings.TrimSpace(getEnv("DB_PORT", "1433")),
			Database:   strings.TrimSpace(os.Getenv("DB_NAME")),
			User:       strings.TrimSpace(os.Getenv("DB_USER")),
			Password:   os.Getenv("DB_PASSWORD"),
			RWUser:     strings.TrimSpace(os.Getenv("DB_RW_USER")),
			RWPassword: os.Getenv("DB_RW_PASSWORD"),
			AppName:    strings.TrimSpace(getEnv("DB_APP_NAME", "medkvadrat-patient-api")),
			// Keep current default (LAN/dev). We will tighten in a later iteration.
			Encrypt:                strings.TrimSpace(getEnv("DB_ENCRYPT", "disable")),
			TrustServerCertificate: mustBool(getEnv("DB_TRUST_SERVER_CERT", "false")),
		},
		Auth: AuthConfig{
			Mode:              strings.ToLower(strings.TrimSpace(getEnv("AUTH_MODE", "dev"))),
			PilotCode:         strings.TrimSpace(os.Getenv("AUTH_PILOT_CODE")),
			EnforceWhitelist:  parseOptionalBool(os.Getenv("AUTH_ENFORCE_WHITELIST")),
			CookieSecure:      boolOr(os.Getenv("LK_COOKIE_SECURE"), true),
			WebRefreshTTL:     time.Duration(positiveOr(mustInt(getEnv("LK_WEB_REFRESH_TTL_HOURS", "12"), 12), 12)) * time.Hour,
			WebIdleMin:        time.Duration(positiveOr(mustInt(getEnv("LK_WEB_IDLE_MIN", "20"), 20), 20)) * time.Minute,
		},
		OTP: OTPConfig{
			TTLSeconds:          mustInt(getEnv("OTP_TTL_SECONDS", "300"), 300),
			HMACSecret:          strings.TrimSpace(os.Getenv("OTP_HMAC_SECRET")),
			RateWindowSeconds:   mustInt(getEnv("OTP_RATE_WINDOW_SECONDS", "900"), 900),
			RatePhoneLimit:      mustInt(getEnv("OTP_RATE_PHONE_LIMIT", "5"), 5),
			RateIPLimit:         mustInt(getEnv("OTP_RATE_IP_LIMIT", "10"), 10),
			RateMaxAttemptLimit: mustInt(getEnv("OTP_RATE_MAX_ATTEMPT_LIMIT", "20"), 20),
		},
		JWT: JWTConfig{
			Secret:         strings.TrimSpace(os.Getenv("JWT_SECRET")),
			AccessTTLMin:   mustInt(getEnv("JWT_ACCESS_TTL_MIN", "15"), 15),
			RefreshTTLDays: mustInt(getEnv("JWT_REFRESH_TTL_DAYS", "30"), 30),
			Issuer:         strings.TrimSpace(getEnv("JWT_ISSUER", "medkvadrat-patient-api")),
		},
		SMTP: SMTPConfig{
			Host:      strings.TrimSpace(getEnv("SMTP_HOST", "")),
			Port:      mustInt(getEnv("SMTP_PORT", "587"), 587),
			User:      strings.TrimSpace(getEnv("SMTP_USER", "")),
			Password:  os.Getenv("SMTP_PASSWORD"),
			FromName:  strings.TrimSpace(getEnv("SMTP_FROM_NAME", "МедКвадрат")),
			FromEmail: strings.TrimSpace(getEnv("SMTP_FROM_EMAIL", "")),
		},
		MaxBotInternalURL: strings.TrimSpace(os.Getenv("MAX_BOT_INTERNAL_URL")),
		BotInternalToken:  strings.TrimSpace(os.Getenv("BOT_INTERNAL_TOKEN")),
		ReminderAllowlistPatients: mustInt64CSV(os.Getenv("REMINDER_ALLOWLIST_PATIENTS")),
		Dashboard: DashboardConfig{
			Password:     os.Getenv("DASHBOARD_PASSWORD"),
			AdminLogin:   strings.TrimSpace(getEnv("DASHBOARD_ADMIN_LOGIN", "admin")),
			Secret:       strings.TrimSpace(os.Getenv("DASHBOARD_SECRET")),
			SessionTTL:   mustDuration(getEnv("DASHBOARD_SESSION_TTL", "12h")),
			CookieSecure: mustBool(getEnv("DASHBOARD_COOKIE_SECURE", "false")),
			AllowedCIDRs: splitCSV(getEnv("DASHBOARD_ALLOWED_CIDRS", "192.168.0.0/16,127.0.0.1/32")),
		},
	}
	if len(cfg.WaitlistExamIDs) == 0 {
		cfg.WaitlistExamIDs = []int64{3118}
	}

	origins, err := ParseWebOrigins(os.Getenv("LK_WEB_ORIGINS"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return Config{}, err
	}
	cfg.Auth.WebOrigins = origins

	linkRaw := strings.TrimSpace(os.Getenv("BOT_LINK_ALLOWLIST_PATIENTS"))
	if linkRaw == "*" {
		cfg.BotLinkAllowAll = true
	} else {
		cfg.BotLinkAllowlistPatients = mustInt64CSV(linkRaw)
	}

	whitelist, err := normalizePilotWhitelist(splitCSV(getEnv("AUTH_PILOT_WHITELIST", "")))
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return Config{}, err
	}
	cfg.Auth.PilotWhitelist = whitelist

	tlsMode, err := normalizeSMTPTLS(getEnv("SMTP_TLS", "starttls"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return Config{}, err
	}
	cfg.SMTP.TLSMode = tlsMode

	if err := cfg.validate(); err != nil {
		// Avoid leaking secrets; print only which vars are missing.
		fmt.Fprintln(os.Stderr, err.Error())
		return Config{}, err
	}
	return cfg, nil
}

// normalizePilotWhitelist applies NormalizePhone to each AUTH_PILOT_WHITELIST entry.
// Unnormalizable entries fail startup without echoing the raw value.
func normalizePilotWhitelist(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for i, entry := range raw {
		n := repo.NormalizePhone(entry)
		if n == "" {
			return nil, fmt.Errorf("AUTH_PILOT_WHITELIST: запись %d не является номером", i+1)
		}
		out = append(out, n)
	}
	return out, nil
}

func (c Config) validate() error {
	var missing []string
	if c.MSSQL.Server == "" {
		missing = append(missing, "DB_SERVER")
	}
	if c.MSSQL.Database == "" {
		missing = append(missing, "DB_NAME")
	}
	if c.MSSQL.User == "" {
		missing = append(missing, "DB_USER")
	}
	if c.MSSQL.Password == "" {
		missing = append(missing, "DB_PASSWORD")
	}
	if c.HTTP.ListenAddr == "" {
		missing = append(missing, "API_PORT")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}

	// In non-dev env, API_TOKEN must be set to protect endpoints.
	if c.Env != "dev" && c.APIToken == "" {
		return errors.New("missing required env var: API_TOKEN (required when ENV != dev)")
	}

	switch c.Auth.Mode {
	case "dev", "pilot", "prod":
	default:
		return fmt.Errorf("invalid AUTH_MODE: %s (allowed: dev|pilot|prod)", c.Auth.Mode)
	}

	if c.Auth.Mode != "dev" {
		if c.OTP.HMACSecret == "" {
			return errors.New("missing required env var: OTP_HMAC_SECRET (required when AUTH_MODE != dev)")
		}
		if c.JWT.Secret == "" {
			return errors.New("missing required env var: JWT_SECRET (required when AUTH_MODE != dev)")
		}
	}
	if c.Auth.Mode == "pilot" && !ValidPilotCode(c.Auth.PilotCode) {
		return errors.New("AUTH_PILOT_CODE is required when AUTH_MODE=pilot: at least 12 characters, digits and latin letters only")
	}
	return nil
}

// ValidPilotCode reports whether AUTH_PILOT_CODE is long enough to be used as the pilot login code.
func ValidPilotCode(code string) bool {
	if len(code) < 12 {
		return false
	}
	for _, r := range code {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// AuthModeWarning is logged at startup when patients can sign in without a delivered code.
func AuthModeWarning(mode string) string {
	if mode == "dev" {
		return "AUTH_MODE=dev: вход без проверки, только для локальной отладки"
	}
	return ""
}

// ClampBookingMaxDays reports whether BOOKING_MAX_DAYS was above the hard cap.
// The caller logs a warning at startup and stores 14.
func ClampBookingMaxDays(n int) (int, bool) {
	if n > 14 {
		return 14, true
	}
	return n, false
}

func positiveOr(n, def int) int {
	if n <= 0 {
		return def
	}
	return n
}

func authorMedecinsID() int64 {
	v, ok := os.LookupEnv("LK_AUTHOR_MEDECINS_ID")
	if !ok || strings.TrimSpace(v) == "" {
		return 2058
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// authorMeddepID defaults to the cabinet department. An explicit 0 or empty value disables booking.
func authorMeddepID() int64 {
	v, ok := os.LookupEnv("LK_AUTHOR_MEDDEP_ID")
	if !ok {
		return 10002309
	}
	if strings.TrimSpace(v) == "" || strings.TrimSpace(v) == "0" {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// ParseBookingPairs reads "1119:10000688,..." . Malformed items are skipped.
func ParseBookingPairs(s string) []BookingPair {
	out := make([]BookingPair, 0)
	for _, part := range splitCSV(s) {
		sub, exam, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		a, errA := strconv.ParseInt(strings.TrimSpace(sub), 10, 64)
		b, errB := strconv.ParseInt(strings.TrimSpace(exam), 10, 64)
		if errA != nil || errB != nil || a <= 0 || b <= 0 {
			continue
		}
		out = append(out, BookingPair{PlSubjID: a, PlExamID: b})
	}
	return out
}

func mustInt(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

func splitCSV(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); strings.TrimSpace(v) != "" {
		return v
	}
	return def
}

// normalizeSMTPTLS: unset/empty → starttls (Compose default); explicit none/off → plain SMTP (:25 relay).
// Unknown values fail startup (do not silently accept arbitrary modes).
func normalizeSMTPTLS(raw string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(raw))
	switch t {
	case "", "starttls", "start_tls":
		return "starttls", nil
	case "none", "off", "false", "0":
		return "none", nil
	case "tls", "ssl", "smtps":
		return "tls", nil
	default:
		return "", fmt.Errorf("SMTP_TLS: неизвестное значение")
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func mustDuration(s string) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return 5 * time.Second
	}
	return d
}

// boolOr keeps def for an empty or unreadable value.
func boolOr(s string, def bool) bool {
	v, err := strconv.ParseBool(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

// parseOptionalBool returns nil when unset/unreadable.
func parseOptionalBool(s string) *bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseBool(s)
	if err != nil {
		return nil
	}
	return &v
}

// WhitelistRequired reports whether AUTH_PILOT_WHITELIST must be enforced.
// pilot mode always; AUTH_ENFORCE_WHITELIST=true always; unset + non-empty list → yes.
func (a AuthConfig) WhitelistRequired() bool {
	if a.Mode == "pilot" {
		return true
	}
	if a.EnforceWhitelist != nil {
		return *a.EnforceWhitelist
	}
	return len(a.PilotWhitelist) > 0
}

func mustBool(s string) bool {
	v, err := strconv.ParseBool(strings.TrimSpace(s))
	if err != nil {
		return false
	}
	return v
}

func mustInt64CSV(s string) []int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]int64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		out = append(out, n)
	}
	return out
}
