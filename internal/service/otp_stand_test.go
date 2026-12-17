package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/handler"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
)

func TestOTP_PilotRequestExpiresAfterSwitchToProd(t *testing.T) {
	s, lite, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	pilotMode(s)
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	s.Config.Auth.Mode = "prod"
	if _, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
	if n := tokenCount(t, lite); n != 0 {
		t.Fatalf("tokens=%d", n)
	}
}

func TestOTP_PilotSelectExpiresAfterSwitchToProd(t *testing.T) {
	s, lite, _ := otpService(t, []otpRow{{id: 11, email: ""}, {id: 12, email: ""}})
	pilotMode(s)
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, testPilotCode)
	if err != nil || len(verified.Candidates) != 2 {
		t.Fatalf("verify class=%s candidates=%d", otpErrClass(err), len(verified.Candidates))
	}
	s.Config.Auth.Mode = "prod"
	if verified.SelectToken == "" {
		t.Fatal("missing select_token")
	}
	if _, err := s.OTPSelectPatient(context.Background(), verified.SelectToken, 11); !isCode(err, 401, "OTP_EXPIRED") {
		t.Fatalf("select class=%s", otpErrClass(err))
	}
	if n := tokenCount(t, lite); n != 0 {
		t.Fatalf("tokens=%d", n)
	}
}

func TestOTP_PilotWithoutPilotCodeIssuesNothing(t *testing.T) {
	s, lite, sent, mock := otpServiceMock(t, nil)
	pilotMode(s)
	s.Config.Auth.PilotCode = "000000"
	if _, err := requestOTP(s); !isCode(err, 500, "INTERNAL") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("medialog_queried class=%s", otpErrClass(err))
	}
	if len(sent) != 0 || otpRowCount(t, lite) != 0 {
		t.Fatalf("mails=%d rows=%d", len(sent), otpRowCount(t, lite))
	}
}

func TestOTPRequest_ProdAnswersAlike(t *testing.T) {
	type otpCase struct {
		name string
		rows []otpRow
	}
	cases := []otpCase{
		{"known", []otpRow{{id: 11, email: "a@example.com"}}},
		{"unknown", []otpRow{}},
		{"no email", []otpRow{{id: 11, email: ""}}},
	}
	outcomes := []string{"sent", "slow", "failed"}
	for _, outcome := range outcomes {
		for _, c := range cases {
			t.Run(outcome+"/"+c.name, func(t *testing.T) {
				s, lite, _ := otpService(t, c.rows)
				var finished atomic.Bool
				sendOTPMail = func(context.Context, *Services, string, string) error {
					defer finished.Store(true)
					switch outcome {
					case "slow":
						time.Sleep(2 * time.Second)
					case "failed":
						return fmt.Errorf("smtp rcpt: %w", &textproto.Error{Code: 550, Msg: "rejected"})
					}
					return nil
				}

				status, body, id := postOTPRequest(t, s)
				if strings.Contains(body, "@") || strings.Contains(body, "a@example.com") {
					t.Fatalf("address leaked: %s", body)
				}
				switch c.name {
				case "no email":
					if status != http.StatusUnprocessableEntity || !strings.Contains(body, "EMAIL_MISSING") {
						t.Fatalf("status=%d body=%s", status, body)
					}
					if finished.Load() {
						t.Fatal("missing email must not be sent")
					}
					return
				case "unknown":
					if status != http.StatusOK {
						t.Fatalf("status=%d body=%s", status, body)
					}
					if !strings.Contains(body, `"delivery":"none"`) {
						t.Fatalf("body=%s", body)
					}
					if finished.Load() {
						t.Fatal("unknown number must not be sent")
					}
				default:
					if outcome == "failed" {
						if status != http.StatusServiceUnavailable || !strings.Contains(body, "EMAIL_UNAVAILABLE") {
							t.Fatalf("status=%d body=%s", status, body)
						}
						if n := otpRowCount(t, lite); n != 0 {
							t.Fatalf("otp rows=%d", n)
						}
						return
					}
					if status != http.StatusOK {
						t.Fatalf("status=%d body=%s", status, body)
					}
					if !finished.Load() {
						t.Fatal("known address must be sent before the answer")
					}
				}
				if c.name == "unknown" {
					if _, err := s.OTPVerify(context.Background(), id, "123456"); !isCode(err, 401, "OTP_INVALID") {
						t.Fatalf("verify class=%s", otpErrClass(err))
					}
				}
			})
		}
	}
}

func TestOTP_PilotWhitelistAnswersAlike(t *testing.T) {
	cases := map[string][]otpRow{
		"one address":       {{id: 11, email: "a@example.com"}},
		"no card":           {},
		"several addresses": {{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}},
	}
	bodies := map[string]string{}
	for name, rows := range cases {
		t.Run(name, func(t *testing.T) {
			s, lite, sent := otpService(t, rows)
			pilotMode(s)
			status, body, id := postOTPRequest(t, s)
			if status != http.StatusOK {
				t.Fatalf("status=%d", status)
			}
			waitOTPMail(s)
			if len(sent) != 0 {
				t.Fatalf("mails=%d", len(sent))
			}
			if !strings.Contains(body, `"delivery":"pilot"`) {
				t.Fatalf("body=%s", body)
			}
			bodies[name] = body

			verified, err := s.OTPVerify(context.Background(), id, testPilotCode)
			switch name {
			case "one address":
				if err != nil || tokenCount(t, lite) != 1 {
					t.Fatalf("verify class=%s", otpErrClass(err))
				}
			case "no card":
				if !isCode(err, 401, "OTP_INVALID") || tokenCount(t, lite) != 0 {
					t.Fatalf("verify class=%s tokens=%d", otpErrClass(err), tokenCount(t, lite))
				}
			case "several addresses":
				if err != nil || verified.SelectToken == "" || len(verified.Candidates) != 2 || tokenCount(t, lite) != 0 {
					t.Fatalf("verify class=%s candidates=%d tokens=%d", otpErrClass(err), len(verified.Candidates), tokenCount(t, lite))
				}
			default:
				t.Fatalf("unexpected case %q", name)
			}
		})
	}
	if bodies["one address"] == "" || bodies["one address"] != bodies["no card"] || bodies["one address"] != bodies["several addresses"] {
		t.Fatalf("bodies differ:\n%s\n%s\n%s", bodies["one address"], bodies["no card"], bodies["several addresses"])
	}
}

// postOTPRequest calls the HTTP handler and returns the body with request_id replaced.
func postOTPRequest(t *testing.T, s *Services) (int, string, string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/otp/request", strings.NewReader(`{"phone":"79990000000"}`))
	handler.AuthHandler{Svc: s, Logger: s.Logger}.OTPRequest(w, req)
	if w.Code < 200 || w.Code >= 300 {
		return w.Code, w.Body.String(), ""
	}
	var env struct {
		Data struct {
			RequestID string `json:"request_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Data.RequestID == "" {
		t.Fatalf("status=%d json_err=%t", w.Code, err != nil)
	}
	return w.Code, strings.Replace(w.Body.String(), env.Data.RequestID, "REQUEST_ID", 1), env.Data.RequestID
}

func TestOTP_SMTPErrorLogHasNoAddress(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "patient@private.example"}})
	var out strings.Builder
	s.Logger = slog.New(slog.NewTextHandler(&out, nil))
	sendOTPMail = func(_ context.Context, _ *Services, email, _ string) error {
		return fmt.Errorf("smtp rcpt: %w", &textproto.Error{Code: 550, Msg: "5.1.1 <" + email + "> mailbox unavailable"})
	}

	if _, err := requestOTP(s); !isCode(err, http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	log := out.String()
	smtpLeak := strings.Contains(log, "@") || strings.Contains(log, "private.example") || strings.Contains(log, "mailbox")
	if smtpLeak {
		t.Fatalf("check=1 class=smtp_text_leak found=%t", true)
	}
	for i, want := range []string{"stage=smtp_send", "code=rejected", "request_id="} {
		if !strings.Contains(log, want) {
			t.Fatalf("check=%d class=log_marker_missing found=false", i+2)
		}
	}
}

func TestOTP_LastAttemptIsComparedOnce(t *testing.T) {
	s, lite, _ := otpService(t, nil)
	lite.SetMaxOpenConns(1)
	hash := otp.HashCodeHMAC("123456", "test-secret")
	err := otp.NewRepo(lite).Create(context.Background(), otp.RequestRow{
		RequestID:      "last",
		Phone:          "79990000000",
		CodeHash:       `["` + hash + `"]`,
		CandidatesJSON: `[{"code_hash":"` + hash + `","candidates":[{"patient_id":11}]}]`,
		Attempts:       2,
		ExpiresAt:      time.Now().Add(5 * time.Minute),
		Format:         otp.FormatAddresses,
		IssuedMode:     "prod",
	})
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	compared, exceeded := 0, 0
	var other []error
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := s.OTPVerify(context.Background(), "last", fmt.Sprintf("%06d", 900000+i))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case isCode(err, 401, "OTP_INVALID"):
				compared++
			case isCode(err, 401, "OTP_ATTEMPTS_EXCEEDED"):
				exceeded++
			default:
				other = append(other, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	row, err := otp.NewRepo(lite).Get(context.Background(), "last")
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if compared != 1 || exceeded != 7 || len(other) != 0 || row.Attempts != 3 || tokenCount(t, lite) != 0 {
		t.Fatalf("compared=%d exceeded=%d other_n=%d attempts=%d", compared, exceeded, len(other), row.Attempts)
	}
}

func TestOTP_RightCodeSpendsAnAttempt(t *testing.T) {
	s, lite, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	res, err := requestOTP(s)
	if err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if _, err := s.OTPVerify(context.Background(), res.RequestID, sent["a@example.com"]); err != nil {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	row, err := otp.NewRepo(lite).Get(context.Background(), res.RequestID)
	if err != nil || row.Attempts != 1 {
		t.Fatalf("attempts=%d scan_err=%t", row.Attempts, err != nil)
	}
}
