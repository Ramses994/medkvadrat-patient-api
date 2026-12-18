package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

func TestBuildFamilyExpansion_IntersectsActivePhone(t *testing.T) {
	active := []repo.OTPPatient{
		{PatientID: 22, LastName: "A"},
		{PatientID: 33, LastName: "B"},
	}
	locked := []otp.CandidatesItem{{PatientID: 11}, {PatientID: 22}}
	got := buildFamilyExpansion([]int64{11, 22}, []int64{44}, active, locked)
	ids := map[int64]bool{}
	for _, c := range got {
		ids[c.PatientID] = true
	}
	if len(got) != 2 || !ids[22] || !ids[33] || ids[11] || ids[44] {
		t.Fatalf("class=formula n=%d stale=%t excluded=%t", len(got), ids[11], ids[44])
	}
	if len(buildFamilyExpansion([]int64{11}, nil, nil, locked)) != 0 {
		t.Fatal("class=empty_active")
	}
}

func TestOTP_Max_BindingRevokeAfterVerifyBeforeSelect(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 3) // request + verify + select recheck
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
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || verified.SelectToken == "" || verified.Access != "" {
		t.Fatalf("check=3 class=%s token_empty=%t access=%t", otpErrClass(err), verified.SelectToken == "", verified.Access != "")
	}
	mock.mu.Lock()
	mock.listErr = maxbot.ErrNotLinked
	mock.mu.Unlock()
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=4 select_reauth class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=5 token_after_revoke")
	}
}

func TestOTP_Max_BindingsUnavailableRefusesVerifyAndSelect(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 2) // request + verify read before bindings fail
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11}}}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	mock.mu.Lock()
	mock.listErr = maxbot.ErrUnavailable
	mock.mu.Unlock()
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") || verified.SelectToken != "" || verified.Access != "" {
		t.Fatalf("check=2 verify_unavailable class=%s token=%t access=%t", otpErrClass(err), verified.SelectToken != "", verified.Access != "")
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=3 token_after_verify_outage")
	}

	expectOTPPatientsN(sqlMock, rows, 3) // request + verify + select recheck
	mock.mu.Lock()
	mock.listErr = nil
	mock.mu.Unlock()
	res2, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=4 class=%s", otpErrClass(err))
	}
	codes2 := mock.snapshotCodes()
	verified2, err := s.WebOTPVerify(context.Background(), res2.RequestID, codes2[len(codes2)-1], "")
	if err != nil || verified2.SelectToken == "" {
		t.Fatalf("check=5 class=%s token_empty=%t", otpErrClass(err), verified2.SelectToken == "")
	}
	mock.mu.Lock()
	mock.listErr = maxbot.ErrUnavailable
	mock.mu.Unlock()
	if _, err := s.WebOTPSelectPatient(context.Background(), verified2.SelectToken, 11, ""); !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") {
		t.Fatalf("check=6 select_unavailable class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=7 token_after_select_outage")
	}
}

func TestOTP_Max_PatientsReadFailureRefusesVerify(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	var buf bytes.Buffer
	s.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	rows := []otpRow{{id: 11, email: "a@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 1)
	sqlMock.ExpectQuery("PATIENTS").WillReturnError(errors.New("patient-read-down"))
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11}}}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if !isCode(err, http.StatusBadGateway, "INTERNAL") || verified.Access != "" || verified.SelectToken != "" {
		t.Fatalf("check=2 class=%s access=%t token=%t", otpErrClass(err), verified.Access != "", verified.SelectToken != "")
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=3 token_after_patient_read")
	}
	if !bytes.Contains(buf.Bytes(), []byte("patient_read")) || bytes.Contains(buf.Bytes(), []byte("patient-read-down")) {
		t.Fatalf("check=4 class=log has_class=%t leaked=%t", bytes.Contains(buf.Bytes(), []byte("patient_read")), bytes.Contains(buf.Bytes(), []byte("patient-read-down")))
	}
}

func TestOTP_Email_CardLeavesPhoneBeforeVerify(t *testing.T) {
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	both := []otpRow{{id: 11, email: "family@example.com"}, {id: 22, email: "family@example.com"}}
	live := []otpRow{{id: 22, email: "family@example.com"}}
	expectOTPPatientsN(sqlMock, both, 1)
	expectOTPPatientsN(sqlMock, live, 1) // verify
	expectOTPPatientsN(sqlMock, live, 2) // select recheck + membership
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	code := sent["family@example.com"]
	if code == "" {
		t.Fatal("check=2 class=no_code")
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, code, "")
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("check=3 class=%s token_empty=%t", otpErrClass(err), verified.SelectToken == "")
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if len(ids) != 1 || !ids[22] || ids[11] {
		t.Fatalf("check=4 chooser_n=%d stale=%t kept=%t", len(ids), ids[11], ids[22])
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusForbidden, "FORBIDDEN") {
		t.Fatalf("check=5 gone_select class=%s", otpErrClass(err))
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 22, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 22 {
		t.Fatalf("check=6 kept_select class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Max_BaselineGoneSiblingsStayInChooser(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	atRequest := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}, {id: 33, email: ""}}
	live := []otpRow{{id: 22, email: "b@example.com"}, {id: 33, email: ""}}
	expectOTPPatientsN(sqlMock, atRequest, 1)
	expectOTPPatientsN(sqlMock, live, 1)
	expectOTPPatientsN(sqlMock, live, 2)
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
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("check=3 class=%s token_empty=%t", otpErrClass(err), verified.SelectToken == "")
	}
	ids := map[int64]bool{}
	for _, c := range verified.Candidates {
		ids[c.PatientID] = true
	}
	if ids[11] || !ids[22] || !ids[33] || len(ids) != 2 {
		t.Fatalf("check=4 chooser_n=%d stale=%t", len(ids), ids[11])
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusForbidden, "FORBIDDEN") {
		t.Fatalf("check=5 gone_select class=%s", otpErrClass(err))
	}
	tok, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 22, "")
	if err != nil || tok.Access == "" || tokenPatient(t, lite) != 22 {
		t.Fatalf("check=6 sibling_select class=%s patient=%d", otpErrClass(err), tokenPatient(t, lite))
	}
}

func TestOTP_Max_EmptyActivePhoneFailsClosed(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	card := []otpRow{{id: 11, email: "a@example.com"}}
	expectOTPPatientsN(sqlMock, card, 1)
	expectOTPPatientsN(sqlMock, nil, 1)
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11}}}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if !isCode(err, http.StatusNotFound, "PATIENT_NOT_FOUND") || verified.Access != "" || verified.SelectToken != "" {
		t.Fatalf("check=2 class=%s access=%t token=%t", otpErrClass(err), verified.Access != "", verified.SelectToken != "")
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=3 token_after_empty")
	}

	expectOTPPatientsN(sqlMock, card, 1)
	expectOTPPatientsN(sqlMock, nil, 1)
	res2, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=4 class=%s", otpErrClass(err))
	}
	codes2 := mock.snapshotCodes()
	if _, err := s.OTPVerify(context.Background(), res2.RequestID, codes2[len(codes2)-1]); !isCode(err, http.StatusNotFound, "PATIENT_NOT_FOUND") {
		t.Fatalf("check=5 mobile class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 mobile_token_after_empty")
	}
}

func TestOTP_Max_SelectPatientsReadFailureRefuses(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	var buf bytes.Buffer
	s.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	rows := []otpRow{{id: 11, email: "a@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 2)
	sqlMock.ExpectQuery("PATIENTS").WillReturnError(errors.New("patient-read-down"))
	mock := &mockMaxOTP{bindings: []maxbot.OTPBinding{{UserID: 7, PatientIDs: []int64{11}}}}
	s.MaxOTP = mock
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "max")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	codes := mock.snapshotCodes()
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("check=2 class=%s token_empty=%t", otpErrClass(err), verified.SelectToken == "")
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusBadGateway, "INTERNAL") {
		t.Fatalf("check=3 class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=4 token_after_select_read")
	}
	if bytes.Contains(buf.Bytes(), []byte("patient-read-down")) {
		t.Fatal("check=5 class=raw_error_logged")
	}
}

func TestOTP_Max_DirectRevokeBeforeSelectRequiresReauth(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 3) // request + verify recheck + select recheck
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
	if len(codes) != 2 {
		t.Fatalf("check=2 codes_n=%d", len(codes))
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || verified.SelectToken == "" || len(verified.Candidates) != 1 {
		t.Fatalf("check=3 class=%s token_empty=%t n=%d", otpErrClass(err), verified.SelectToken == "", len(verified.Candidates))
	}
	row, err := otp.NewRepo(s.SQLite).Get(context.Background(), res.RequestID)
	if err != nil || row.AccessScope != otp.AccessScopeDirect || row.RecipientCount != 2 || row.RecipientKey != otp.MaxRecipientKey(1) {
		t.Fatal("check=4 class=lock_snapshot")
	}
	mock.mu.Lock()
	mock.bindings = []maxbot.OTPBinding{{UserID: 2, PatientIDs: []int64{22}}}
	mock.mu.Unlock()
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=5 select_reauth class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 token_after_revoke")
	}
}

func TestOTP_Max_DirectReplaceSameCountRequiresReauth(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 3)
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
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("check=2 class=%s token_empty=%t", otpErrClass(err), verified.SelectToken == "")
	}
	mock.mu.Lock()
	mock.bindings = []maxbot.OTPBinding{
		{UserID: 3, PatientIDs: []int64{11}},
		{UserID: 2, PatientIDs: []int64{22}},
	}
	mock.mu.Unlock()
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=3 replace_reauth class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=4 token_after_replace")
	}
}

func TestOTP_Max_DirectBindingsUnavailableAtSelect(t *testing.T) {
	s, lite, _, sqlMock := otpServiceMock(t, nil)
	rows := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}
	expectOTPPatientsN(sqlMock, rows, 3)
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
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, codes[0], "")
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("check=2 class=%s token_empty=%t", otpErrClass(err), verified.SelectToken == "")
	}
	mock.mu.Lock()
	mock.listErr = maxbot.ErrUnavailable
	mock.mu.Unlock()
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusServiceUnavailable, "MAX_UNAVAILABLE") {
		t.Fatalf("check=3 select_unavailable class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=4 token_after_outage")
	}
}

func TestOTP_Email_DirectMailboxReplacedSameCountRequiresReauth(t *testing.T) {
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	original := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}
	replaced := []otpRow{{id: 11, email: "c@example.com"}, {id: 22, email: "b@example.com"}}
	expectOTPPatientsN(sqlMock, original, 2) // request + verify
	expectOTPPatientsN(sqlMock, replaced, 1) // select recheck
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	code := sent["a@example.com"]
	if code == "" || sent["b@example.com"] == "" {
		t.Fatal("check=2 class=no_code")
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, code, "")
	if err != nil || verified.SelectToken == "" || len(verified.Candidates) != 1 {
		t.Fatalf("check=3 class=%s token_empty=%t n=%d", otpErrClass(err), verified.SelectToken == "", len(verified.Candidates))
	}
	row, err := otp.NewRepo(s.SQLite).Get(context.Background(), res.RequestID)
	wantKey := otp.MailboxRecipientKey(s.otpHMACSecret(), "a@example.com")
	if err != nil || row.AccessScope != otp.AccessScopeDirect || row.RecipientCount != 2 || row.RecipientKey != wantKey {
		t.Fatal("check=4 class=lock_snapshot")
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=5 replace_reauth class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=6 token_after_replace")
	}
}

func TestOTP_Email_DirectMailboxRevokedBeforeSelectRequiresReauth(t *testing.T) {
	s, lite, sent, sqlMock := otpServiceMock(t, nil)
	original := []otpRow{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}}
	revoked := []otpRow{{id: 22, email: "b@example.com"}}
	expectOTPPatientsN(sqlMock, original, 2)
	expectOTPPatientsN(sqlMock, revoked, 1)
	s.Config.Auth.Mode = "prod"

	res, err := s.OTPRequest(context.Background(), "79990000000", "127.0.0.1", "email")
	if err != nil {
		t.Fatalf("check=1 class=%s", otpErrClass(err))
	}
	waitOTPMail(s)
	code := sent["a@example.com"]
	if code == "" {
		t.Fatal("check=2 class=no_code")
	}
	verified, err := s.WebOTPVerify(context.Background(), res.RequestID, code, "")
	if err != nil || verified.SelectToken == "" {
		t.Fatalf("check=3 class=%s token_empty=%t", otpErrClass(err), verified.SelectToken == "")
	}
	if _, err := s.WebOTPSelectPatient(context.Background(), verified.SelectToken, 11, ""); !isCode(err, http.StatusUnauthorized, "OTP_INVALID") {
		t.Fatalf("check=4 revoke_reauth class=%s", otpErrClass(err))
	}
	if tokenCount(t, lite) != 0 {
		t.Fatal("check=5 token_after_revoke")
	}
}
