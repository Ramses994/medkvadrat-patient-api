package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/config"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/handler"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
)

type mockMaxOTP struct {
	mu          sync.Mutex
	calls       int
	listCalls   int
	lastPh      string
	lastTTL     int
	lastAllowed []int64
	codes       []string
	result      maxbot.DeliverResult
	bindings    []maxbot.OTPBinding
	// deliverIDs, when set for a user, overrides PatientIDs returned by Deliver (shrink/expand cases).
	deliverIDs map[int64][]int64
	failUsers  map[int64]error
	err        error
	listErr    error
	blockStart chan struct{}
	blockUntil <-chan struct{}
}

func (m *mockMaxOTP) ListBindings(_ context.Context, _ string, allowed []int64) ([]maxbot.OTPBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listCalls++
	if m.listErr != nil {
		return nil, m.listErr
	}
	if m.err != nil {
		return nil, m.err
	}
	if len(m.bindings) > 0 {
		out := make([]maxbot.OTPBinding, len(m.bindings))
		copy(out, m.bindings)
		return out, nil
	}
	ids := append([]int64(nil), m.result.PatientIDs...)
	if len(ids) == 0 && m.result.PatientID > 0 {
		ids = []int64{m.result.PatientID}
	}
	if len(ids) == 0 && len(allowed) > 0 {
		ids = []int64{allowed[0]}
	}
	if len(ids) == 0 {
		return nil, maxbot.ErrNotLinked
	}
	uid := m.result.UserID
	if uid == 0 {
		uid = 1
	}
	return []maxbot.OTPBinding{{UserID: uid, PatientIDs: ids}}, nil
}

func (m *mockMaxOTP) Deliver(ctx context.Context, phone, code string, ttl int, userID int64, allowed []int64) (maxbot.DeliverResult, error) {
	m.mu.Lock()
	m.calls++
	m.lastPh = phone
	m.lastTTL = ttl
	m.lastAllowed = append([]int64(nil), allowed...)
	m.codes = append(m.codes, code)
	start := m.blockStart
	until := m.blockUntil
	res := m.result
	err := m.err
	bindings := append([]maxbot.OTPBinding(nil), m.bindings...)
	failUsers := m.failUsers
	var overrideIDs map[int64][]int64
	if m.deliverIDs != nil {
		overrideIDs = make(map[int64][]int64, len(m.deliverIDs))
		for uid, ids := range m.deliverIDs {
			overrideIDs[uid] = append([]int64(nil), ids...)
		}
	}
	m.mu.Unlock()

	if start != nil {
		select {
		case <-start:
		default:
			close(start)
		}
	}
	if until != nil {
		select {
		case <-ctx.Done():
			return maxbot.DeliverResult{}, ctx.Err()
		case <-until:
		}
	}
	if err != nil {
		return maxbot.DeliverResult{}, err
	}
	if userID <= 0 {
		return maxbot.DeliverResult{}, maxbot.ErrUnavailable
	}
	if failUsers != nil {
		if ferr, ok := failUsers[userID]; ok {
			return maxbot.DeliverResult{}, ferr
		}
	}
	for _, b := range bindings {
		if b.UserID != userID || !otpAllowedOverlap(b.PatientIDs, allowed) {
			continue
		}
		ids := otpIntersectIDs(b.PatientIDs, allowed)
		if len(ids) == 0 {
			continue
		}
		if overrideIDs != nil {
			if over, ok := overrideIDs[userID]; ok {
				ids = append([]int64(nil), over...)
			}
		}
		if len(ids) == 0 {
			continue
		}
		return maxbot.DeliverResult{PatientID: ids[0], PatientIDs: ids, UserID: b.UserID}, nil
	}
	if res.UserID != 0 && res.UserID != userID {
		return maxbot.DeliverResult{}, maxbot.ErrNotLinked
	}
	if res.PatientID == 0 && len(allowed) > 0 {
		res.PatientID = allowed[0]
		res.UserID = userID
	}
	if res.UserID == 0 {
		res.UserID = userID
	}
	if len(res.PatientIDs) == 0 && res.PatientID > 0 {
		res.PatientIDs = otpIntersectIDs([]int64{res.PatientID}, allowed)
		if len(res.PatientIDs) == 0 {
			res.PatientIDs = []int64{res.PatientID}
		}
	} else if len(res.PatientIDs) > 0 {
		res.PatientIDs = otpIntersectIDs(res.PatientIDs, allowed)
		if len(res.PatientIDs) > 0 {
			res.PatientID = res.PatientIDs[0]
		}
	}
	return res, nil
}

func otpAllowedOverlap(a, b []int64) bool {
	set := map[int64]struct{}{}
	for _, id := range b {
		set[id] = struct{}{}
	}
	for _, id := range a {
		if _, ok := set[id]; ok {
			return true
		}
	}
	return false
}

func otpIntersectIDs(a, b []int64) []int64 {
	set := map[int64]struct{}{}
	for _, id := range b {
		set[id] = struct{}{}
	}
	out := make([]int64, 0, len(a))
	for _, id := range a {
		if _, ok := set[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

func (m *mockMaxOTP) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *mockMaxOTP) snapshotCodes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.codes...)
}

func TestOTP_Max_DevDeliversCodeThroughChannelOnly(t *testing.T) {
	s, _, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatientsN(sqlMock, []otpRow{{id: 11, email: "a@example.com"}}, 2) // request + family recheck
	mock := &mockMaxOTP{result: maxbot.DeliverResult{PatientID: 11, UserID: 7}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "dev"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 1 || codes[0] == "" || res.RequestID == "" {
		t.Fatalf("check=2 codes_n=%d req_empty=%t", len(codes), res.RequestID == "")
	}
	body, err := json.Marshal(res)
	if err != nil {
		t.Fatal("marshal_response")
	}
	if strings.Contains(string(body), "dev_code") || strings.Contains(string(body), codes[0]) {
		t.Fatal("http_body_leaks_code")
	}
	if _, err := s.OTPVerify(context.Background(), res.RequestID, codes[0]); err != nil {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
}

func TestOTP_Max_PilotRandomCodesIndependent(t *testing.T) {
	s, _, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatientsN(sqlMock, []otpRow{{id: 11, email: ""}}, 4) // two requests + two family rechecks
	mock := &mockMaxOTP{}
	s.MaxOTP = mock
	s.Config.Auth = config.AuthConfig{
		Mode:           "pilot",
		PilotWhitelist: []string{"79990000000"},
		PilotCode:      "PilotCode12ab",
	}

	res1, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	res2, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=2 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 2 {
		t.Fatalf("check=3 codes_n=%d", len(codes))
	}
	if codes[0] == "PilotCode12ab" || codes[1] == "PilotCode12ab" {
		t.Fatal("MAX must not use AUTH_PILOT_CODE")
	}
	if codes[0] == codes[1] {
		t.Fatal("MAX codes must be independent random values")
	}
	if _, err := s.OTPVerify(context.Background(), res1.RequestID, codes[0]); err != nil {
		t.Fatalf("verify class=%s", otpErrClass(err))
	}
	if _, err := s.OTPVerify(context.Background(), res2.RequestID, "PilotCode12ab"); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("pilot_secret_forbid class=%s", otpErrClass(err))
	}
}

func TestOTP_Max_PatientIsolation(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatientsN(sqlMock, []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}, 2)
	mock := &mockMaxOTP{result: maxbot.DeliverResult{PatientID: 11, UserID: 7}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 1 {
		t.Fatalf("check=2 codes_n=%d", len(codes))
	}
	row, err := otp.NewRepo(lite).Get(context.Background(), res.RequestID)
	if err != nil {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	groups, err := otp.DecodeAddresses(row)
	candN := 0
	if len(groups) == 1 {
		candN = len(groups[0].Candidates)
	}
	pidOK := len(groups) == 1 && candN == 1 && groups[0].Candidates[0].PatientID == 11
	if err != nil || !pidOK {
		t.Fatalf("check=4 groups_n=%d cand_n=%d decode_err=%t pid_ok=%t", len(groups), candN, err != nil, pidOK)
	}
	verified, err := s.OTPVerify(context.Background(), res.RequestID, codes[0])
	if err != nil || verified.Access == "" {
		t.Fatalf("check=5 class=%s access_empty=%t", otpErrClass(err), verified.Access == "")
	}
	if tokenPatient(t, lite) != 11 {
		t.Fatalf("check=6 opened_patient=%d", tokenPatient(t, lite))
	}
	if _, err := s.OTPSelectPatient(context.Background(), res.RequestID, 22); err == nil {
		t.Fatal("check=7 unbound_sibling_selectable")
	}
}

func TestOTP_Max_DeliverShrinksBindingCandidates(t *testing.T) {
	// Binding lists [11,22]; delivery confirms only 11. 22 is excluded and must not return.
	// A minor and an email-less card that were not in the excluded set may still be added.
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	child := time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
		{id: 33, email: "", birth: child},
		{id: 44, email: ""},
	}
	expectOTPPatientsN(sqlMock, rows, 4) // request + family recheck + select recheck + membership
	mock := &mockMaxOTP{
		bindings:   []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11, 22}}},
		deliverIDs: map[int64][]int64{7: {11}},
	}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 1 {
		t.Fatalf("check=2 codes_n=%d", len(codes))
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	if verified.SelectToken == "" || len(verified.Candidates) != 3 {
		t.Fatalf("check=4 web_family_n=%d", len(verified.Candidates))
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if !ids[11] || ids[22] || !ids[33] || !ids[44] {
		t.Fatalf("check=5 excluded_restored=%t n=%d", ids[22], len(ids))
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 22, ""); !isCode(err, http.StatusForbidden, "FORBIDDEN") {
		t.Fatalf("check=6 excluded_select class=%s", otpErrClass(err))
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 33, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 33 {
		t.Fatalf("check=7 minor_select class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Max_BindingRevokeRequiresReauth(t *testing.T) {
	s, _, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 3) // request + web recheck + mobile recheck
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11}}}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 1 {
		t.Fatalf("check=2 codes_n=%d", len(codes))
	}
	mock.mu.Lock()
	mock.listErr = maxbot.ErrNotLinked
	mock.mu.Unlock()
	if _, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], ""); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=3 web_reauth class=%s", otpErrClass(err))
	}
	if _, err := s.OTPVerify(context.Background(), res.RequestID, codes[0]); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=4 mobile_reauth class=%s", otpErrClass(err))
	}
}

func TestOTP_Max_RecipientCountChangeRequiresReauth(t *testing.T) {
	s, _, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 2) // request + web recheck
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11}}}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 1 {
		t.Fatalf("check=2 codes_n=%d", len(codes))
	}
	mock.mu.Lock()
	mock.bindings = []maxbot.OTPBinding{
		{UserID: 7, PatientIDs: []int64{11}},
		{UserID: 8, PatientIDs: []int64{22}},
	}
	mock.mu.Unlock()
	if _, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], ""); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=3 count_reauth class=%s", otpErrClass(err))
	}
}

func TestOTP_Max_DeliverExpandRejected(t *testing.T) {
	// Delivery returning an id outside the binding must reject the group (no session path).
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}})
	mock := &mockMaxOTP{
		bindings:   []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11}}},
		deliverIDs: map[int64][]int64{7: {11, 22}},
	}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	var n int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM otp_requests`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("check=2 otp_rows=%d err_class=%t", n, err != nil)
	}
}

func TestOTP_Max_SoleBindingExpandsAdultChooser(t *testing.T) {
	// One MAX recipient: web chooser lists every MIS card on the phone (adult sibling + child).
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	child := time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
		{id: 33, email: "", birth: child},
	}
	// request + verify expand + select recheck + membership re-read.
	expectOTPPatientsN(sqlMock, rows, 4)
	mock := &mockMaxOTP{result: maxbot.DeliverResult{PatientID: 11, UserID: 7}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 1 {
		t.Fatalf("check=2 codes_n=%d", len(codes))
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	if verified.SelectToken == "" || len(verified.Candidates) != 3 {
		t.Fatalf("check=4 chooser_n=%d", len(verified.Candidates))
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if !ids[11] || !ids[22] || !ids[33] {
		t.Fatalf("check=5 expand_ids n=%d", len(ids))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 token_before_select")
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 33, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 33 {
		t.Fatalf("check=7 child_select class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Max_NotLinked(t *testing.T) {
	s, lite, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrNotLinked}
	s.Config.Auth.Mode = "prod"

	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusNotFound, "MAX_NOT_LINKED") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	var n int
	if err := lite.QueryRow(`SELECT COUNT(*) FROM otp_requests`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("otp_rows=%d scan_err=%t", n, err != nil)
	}
}

func TestOTP_Max_OutsideWhitelist(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	mock := &mockMaxOTP{}
	s.MaxOTP = mock
	s.Config.Auth = config.AuthConfig{
		Mode:           "pilot",
		PilotWhitelist: []string{"79991111111"},
		PilotCode:      "PilotCode12ab",
	}
	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusForbidden, "PILOT_ONLY") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if mock.callCount() != 0 {
		t.Fatal("must not call max for non-whitelist")
	}
}

func TestOTP_Max_WhitelistInProd(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	mock := &mockMaxOTP{err: maxbot.ErrNotLinked}
	s.MaxOTP = mock
	enforce := true
	s.Config.Auth = config.AuthConfig{
		Mode:             "prod",
		EnforceWhitelist: &enforce,
		PilotWhitelist:   []string{"79991111111"},
	}
	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusForbidden, "PILOT_ONLY") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	if mock.callCount() != 0 {
		t.Fatal("whitelist must run before max-bot; MAX_NOT_LINKED must not leak")
	}
}

func TestOTP_Max_UnavailableThenEmailWorks(t *testing.T) {
	s, _, sent, mock := otpServiceMock(t, nil)
	expectOTPPatients(mock, []otpRow{{id: 11, email: "a@example.com"}})
	expectOTPPatients(mock, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrUnavailable}
	s.Config.Auth.Mode = "prod"

	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("email_fallback class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if sent["a@example.com"] == "" || res.Delivery != "email" {
		t.Fatalf("email_fallback delivery_ok=%t mail_ok=%t", res.Delivery == "email", sent["a@example.com"] != "")
	}
}

func TestOTP_Max_ErrorsDoNotBurnIssuedQuota(t *testing.T) {
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateWindowSeconds = 900
	s.Config.OTP.RateIPLimit = 100
	s.Config.OTP.RateMaxAttemptLimit = 50
	lite.SetMaxOpenConns(1)

	// 3× MAX_NOT_LINKED + 3× MAX_UNAVAILABLE + 1× email fallback
	for i := 0; i < 7; i++ {
		expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	}
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrNotLinked}
	for i := 0; i < 3; i++ {
		if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "max"); !isCode(err, http.StatusNotFound, "MAX_NOT_LINKED") {
			t.Fatalf("not_linked #%d class=%s", i, otpErrClass(err))
		}
	}
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrUnavailable}
	for i := 0; i < 3; i++ {
		if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "max"); !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") {
			t.Fatalf("unavailable #%d class=%s", i, otpErrClass(err))
		}
	}
	res, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "email")
	if err != nil {
		t.Fatalf("email_after_max class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	if res.Delivery != "email" || sent["a@example.com"] == "" {
		t.Fatalf("email_after_max delivery_ok=%t mail_ok=%t", res.Delivery == "email", sent["a@example.com"] != "")
	}
}

func TestOTP_Max_MissingChannelIsEmail(t *testing.T) {
	s, _, sent := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	s.Config.Auth.Mode = "prod"
	res, err := requestOTP(s)
	if err != nil || res.Delivery != "email" || sent["a@example.com"] == "" {
		t.Fatalf("default_email delivery_ok=%t mail_ok=%t class=%s", res.Delivery == "email", sent["a@example.com"] != "", otpErrClass(err))
	}
}

func TestOTP_Max_SharedRateLimitFive(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	maxMock := &mockMaxOTP{}
	s.MaxOTP = maxMock
	s.Config.Auth.Mode = "prod"
	s.Config.OTP.RatePhoneLimit = 5
	s.Config.OTP.RateWindowSeconds = 900
	s.Config.OTP.RateIPLimit = 100
	lite.SetMaxOpenConns(1)

	// 3 email + 2 max issued + 6th email (hits Medialog then Reserve → 429).
	for i := 0; i < 6; i++ {
		expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	}
	for i := 0; i < 3; i++ {
		if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "email"); err != nil {
			t.Fatalf("email #%d class=%s", i, otpErrClass(err))
		}
		waitOTPMail(s)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "max"); err != nil {
			t.Fatalf("max #%d class=%s", i, otpErrClass(err))
		}
	}
	_, err := s.OTPRequest(context.Background(), "79990000000", "10.0.0.1", "email")
	if !isCode(err, http.StatusTooManyRequests, "RATE_LIMITED") {
		t.Fatalf("rate_limit_6th class=%s", otpErrClass(err))
	}
}

func TestOTP_Max_CancelCleansOTP(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatients(sqlMock, []otpRow{{id: 11, email: "a@example.com"}})
	started := make(chan struct{})
	release := make(chan struct{})
	s.MaxOTP = &mockMaxOTP{blockStart: started, blockUntil: release}
	s.Config.Auth.Mode = "prod"

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := s.OTPRequest(ctx, "79990000000", "127.0.0.1", "max")
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("deliver did not start")
	}
	cancel()
	close(release)
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected error after cancel")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OTPRequest hung")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var n int
		if err := lite.QueryRow(`SELECT COUNT(*) FROM otp_requests`).Scan(&n); err != nil {
			t.Fatal("otp_row_scan")
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("otp rows left=%d", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func expectOTPPatients(mock sqlmock.Sqlmock, rows []otpRow) {
	expectOTPPatientsN(mock, rows, 1)
}

// expectOTPPatientsN queues n identical PATIENTS lookups (request + expand/select re-reads).
func expectOTPPatientsN(mock sqlmock.Sqlmock, rows []otpRow, n int) {
	adultBirth := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		rr := sqlmock.NewRows([]string{
			"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "POCHTA", "EMAIL", "BIRTH_DATE", "NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
		})
		for _, row := range rows {
			birth := any(adultBirth)
			if row.noDefault {
				birth = row.birth
			} else if row.birth != nil {
				birth = row.birth
			}
			rr.AddRow(row.id, "Profile", "", "", row.pochta, row.email, birth, 0, 0, "79990000000", "", "")
		}
		mock.ExpectQuery("PATIENTS").WillReturnRows(rr)
	}
}

func TestOTP_Max_MultiBindingChooser(t *testing.T) {
	// Sole MAX recipient with several linked ids → web expand to every MIS card on the phone.
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	child := time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []otpRow{
		{id: 11, email: "a@example.com"},
		{id: 22, email: "b@example.com"},
		{id: 33, email: "c@example.com"},
		{id: 44, email: "", birth: child},
	}
	expectOTPPatientsN(sqlMock, rows, 4) // request + expand + select recheck + membership
	mock := &mockMaxOTP{result: maxbot.DeliverResult{
		PatientID:  11,
		PatientIDs: []int64{11, 22},
		UserID:     7,
	}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 1 {
		t.Fatalf("check=2 codes_n=%d", len(codes))
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	if verified.SelectToken == "" || len(verified.Candidates) != 4 {
		t.Fatalf("check=4 chooser_n=%d token_empty=%t", len(verified.Candidates), verified.SelectToken == "")
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if !ids[11] || !ids[22] || !ids[33] || !ids[44] {
		t.Fatalf("check=5 sole_binding_expand n=%d", len(ids))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 token_before_select")
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 44, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 44 {
		t.Fatalf("check=7 expanded_select class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Max_SharedPhoneMutualForbidden(t *testing.T) {
	// Two users share a phone; one request issues independent codes/confirmations per user_id.
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}
	// Spare PATIENTS rows so verify/select re-reads still succeed under sqlmock.
	expectOTPPatientsN(sqlMock, rows, 4)
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{
		{UserID: 1, PatientIDs: []int64{11}},
		{UserID: 2, PatientIDs: []int64{22}},
	}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 2 || mock.callCount() != 2 {
		t.Fatalf("check=2 codes_n=%d delivers=%d", len(codes), mock.callCount())
	}
	if codes[0] == codes[1] {
		t.Fatal("check=3 codes_must_differ")
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || len(verified.Candidates) != 1 || verified.Candidates[0].PatientID != 11 {
		t.Fatalf("check=4 class=%s n=%d", otpErrClass(err), len(verified.Candidates))
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 22, ""); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("check=5 mutual_forbid class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 token_after_forbid")
	}

	res2, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=7 class=%s", otpErrClass(err))
	}
	codes2 := mock.snapshotCodes()
	verified2, err := s.WebOTPVerify(context.Background(), res2.RequestID, codes2[len(codes2)-1], "")
	if err != nil || len(verified2.Candidates) != 1 || verified2.Candidates[0].PatientID != 22 {
		t.Fatalf("check=8 class=%s n=%d", otpErrClass(err), len(verified2.Candidates))
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified2.SelectToken, 11, ""); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("check=9 mutual_forbid class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=10 no_session_forbidden")
	}
}

func TestOTP_Max_PartialDeliverBindings(t *testing.T) {
	// One recipient's send failure must not invalidate the other recipient's confirmation.
	// Verify may re-list bindings and re-read cards; expand must stay off while two bindings exist.
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	expectOTPPatientsN(sqlMock, []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}, 4)
	mock := &mockMaxOTP{
		bindings: []maxbot.OTPBinding{
			{UserID: 1, PatientIDs: []int64{11}},
			{UserID: 2, PatientIDs: []int64{22}},
		},
		failUsers: map[int64]error{2: maxbot.ErrUnavailable},
	}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"
	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	if mock.callCount() != 2 {
		t.Fatalf("check=2 delivers=%d", mock.callCount())
	}
	codes := mock.snapshotCodes()
	if len(codes) != 2 {
		t.Fatalf("check=3 codes_n=%d", len(codes))
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || len(verified.Candidates) != 1 || verified.Candidates[0].PatientID != 11 {
		t.Fatalf("check=4 class=%s n=%d", otpErrClass(err), len(verified.Candidates))
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 22, ""); !isCode(err, 403, "FORBIDDEN") {
		t.Fatalf("check=5 failed_sibling class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 no_session_forbidden")
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("check=7 ok_binding class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Max_TwoUsersSameCard_PartialDeliver(t *testing.T) {
	// Two MAX users confirmed on the same adult card — independent codes; partial keeps the other.
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}}
	// request + verify recheck + select recheck + membership. Direct does not expand.
	expectOTPPatientsN(sqlMock, rows, 4)
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{
		{UserID: 1, PatientIDs: []int64{11}},
		{UserID: 2, PatientIDs: []int64{11}},
	}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	if len(codes) != 2 || codes[0] == codes[1] || mock.callCount() != 2 {
		t.Fatalf("check=2 codes_n=%d delivers=%d", len(codes), mock.callCount())
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || len(verified.Candidates) != 1 || verified.Candidates[0].PatientID != 11 {
		t.Fatalf("check=3 class=%s n=%d", otpErrClass(err), len(verified.Candidates))
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 11 {
		t.Fatalf("check=4 class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}

	expectOTPPatientsN(sqlMock, rows, 2) // second request + expand attempt
	mock.failUsers = map[int64]error{2: maxbot.ErrUnavailable}
	res2, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=5 class=%s", otpErrClass(err))
	}
	codes2 := mock.snapshotCodes()
	verified2, err := s.WebOTPVerify(context.Background(), res2.RequestID, codes2[len(codes2)-2], "")
	if err != nil || len(verified2.Candidates) != 1 || verified2.Candidates[0].PatientID != 11 {
		t.Fatalf("check=6 class=%s n=%d", otpErrClass(err), len(verified2.Candidates))
	}
}

func TestOTP_Max_InvalidChannel(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	_, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "sms")
	if !isCode(err, http.StatusBadRequest, "VALIDATION") {
		t.Fatalf("class=%s", otpErrClass(err))
	}
}

func TestOTP_Max_HTTPHandlerChannel(t *testing.T) {
	s, _, _ := otpService(t, []otpRow{{id: 11, email: "a@example.com"}})
	s.MaxOTP = &mockMaxOTP{err: maxbot.ErrNotLinked}
	s.Config.Auth.Mode = "prod"
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/otp/request", strings.NewReader(`{"phone":"79990000000","channel":"max"}`))
	handler.AuthHandler{Svc: s, Logger: s.Logger}.OTPRequest(w, req)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "MAX_NOT_LINKED") {
		t.Fatalf("status=%d linked_code=%t", w.Code, strings.Contains(w.Body.String(), "MAX_NOT_LINKED"))
	}
}
