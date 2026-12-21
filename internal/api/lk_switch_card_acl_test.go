package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/auth"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
)

func expectProfile(mock sqlmock.Sqlmock, id int64) {
	adultBirth := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	rr := sqlmock.NewRows([]string{
		"NOM", "PRENOM", "PATRONYME", "PHONE", "NE_LE", "BIRTH_TEXT", "POCHTA", "EMAIL",
	}).AddRow("Profile", "", "", "79990000000", adultBirth, "", "a@example.com", "")
	mock.ExpectQuery("PATIENTS_ID").WillReturnRows(rr)
	_ = id
}

func expectPhoneCards(mock sqlmock.Sqlmock, rows []otpPhoneCard) {
	adultBirth := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	rr := sqlmock.NewRows([]string{
		"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "POCHTA", "EMAIL", "BIRTH_DATE", "NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
	})
	for _, row := range rows {
		email := row.email
		if email == "" {
			email = "a@example.com"
		}
		rr.AddRow(row.id, "Profile", "", "", email, "", adultBirth, 0, 0, "79990000000", "", "")
	}
	mock.ExpectQuery("MOBIL_TELEFON").WillReturnRows(rr)
}

type otpPhoneCard struct {
	id    int64
	email string
}

func webLoginCards(t *testing.T, e *webEnv, ids ...int64) (access string, cookie *http.Cookie) {
	t.Helper()
	rid := e.otpRequest(t, ids...)
	w := e.do(webReq{method: http.MethodPost, path: "/api/auth/otp/verify", web: true, origin: webOrigin,
		body: `{"request_id":"` + rid + `","code":"` + webCode + `"}`})
	if w.Code != http.StatusOK {
		t.Fatalf("verify %d", w.Code)
	}
	st := selectTokenOf(t, w)
	w = e.do(webReq{method: http.MethodPost, path: "/api/auth/otp/select-patient", web: true, origin: webOrigin,
		body: `{"select_token":"` + st + `","patient_id":` + itoa64(ids[0]) + `}`})
	if w.Code != http.StatusOK {
		t.Fatalf("select %d", w.Code)
	}
	access, _ = dataOf(t, w)["access"].(string)
	if access == "" {
		t.Fatal("no access")
	}
	cookie = refreshCookie(t, w)
	if cookie == nil || cookie.Value == "" {
		t.Fatal("no cookie")
	}
	return access, cookie
}

func itoa64(n int64) string {
	return jsonNumber(n)
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func listCardIDs(t *testing.T, body []byte) []int64 {
	t.Helper()
	var env struct {
		Data []struct {
			PatientID int64 `json:"patient_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatal(err)
	}
	out := make([]int64, 0, len(env.Data))
	for _, c := range env.Data {
		out = append(out, c.PatientID)
	}
	return out
}

func TestWebSession_FamilyChooserCanSwitchWithoutOTP(t *testing.T) {
	e := newWebEnv(t)
	access, cookie := webLoginCards(t, e, 11, 12)
	e.resetMIS(t)
	expectProfile(e.mock, 11)
	expectPhoneCards(e.mock, []otpPhoneCard{{id: 11}, {id: 12}})

	w := e.do(webReq{method: http.MethodGet, path: "/api/auth/cards", web: true, origin: webOrigin,
		cookie: cookie.Value, access: access})
	if w.Code != http.StatusOK {
		t.Fatalf("cards %d", w.Code)
	}
	got := listCardIDs(t, w.Body.Bytes())
	if len(got) != 2 {
		t.Fatalf("family cards=%d", len(got))
	}

	e.resetMIS(t)
	expectProfile(e.mock, 11)
	expectPhoneCards(e.mock, []otpPhoneCard{{id: 11}, {id: 12}})
	w = e.do(webReq{method: http.MethodPost, path: "/api/auth/switch-card", web: true, origin: webOrigin,
		cookie: cookie.Value, access: access, body: `{"patient_id":12}`})
	if w.Code != http.StatusOK {
		t.Fatalf("switch %d", w.Code)
	}
	next, _ := dataOf(t, w)["access"].(string)
	claims, err := auth.ParseAccess([]byte(e.cfg.JWT.Secret), next)
	if err != nil || claims.Sub != 12 {
		t.Fatalf("switched sub mismatch err=%t", err != nil)
	}
}

func TestWebSession_DirectScopeCannotSwitchOutsideChooser(t *testing.T) {
	e := newWebEnv(t)
	e.resetMIS(t)
	expectDirectMailboxes(e.mock, 16)
	rid := directOTPRequest(t, e)
	w := e.do(webReq{method: http.MethodPost, path: "/api/auth/otp/verify", web: true, origin: webOrigin,
		body: `{"request_id":"` + rid + `","code":"` + webCode + `"}`})
	if w.Code != http.StatusOK {
		t.Fatalf("verify %d", w.Code)
	}
	st := selectTokenOf(t, w)
	w = e.do(webReq{method: http.MethodPost, path: "/api/auth/otp/select-patient", web: true, origin: webOrigin,
		body: `{"select_token":"` + st + `","patient_id":11}`})
	if w.Code != http.StatusOK {
		t.Fatalf("select %d", w.Code)
	}
	access, _ := dataOf(t, w)["access"].(string)
	cookie := refreshCookie(t, w)
	if access == "" || cookie == nil {
		t.Fatal("login incomplete")
	}

	e.resetMIS(t)
	expectProfile(e.mock, 11)
	expectPhoneCards(e.mock, []otpPhoneCard{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}})
	w = e.do(webReq{method: http.MethodGet, path: "/api/auth/cards", web: true, origin: webOrigin,
		cookie: cookie.Value, access: access})
	if w.Code != http.StatusOK {
		t.Fatalf("cards %d", w.Code)
	}
	got := listCardIDs(t, w.Body.Bytes())
	if len(got) != 1 || got[0] != 11 {
		t.Fatalf("direct cards leaked n=%d", len(got))
	}

	e.resetMIS(t)
	expectProfile(e.mock, 11)
	expectPhoneCards(e.mock, []otpPhoneCard{{id: 11, email: "a@example.com"}, {id: 22, email: "b@example.com"}})
	w = e.do(webReq{method: http.MethodPost, path: "/api/auth/switch-card", web: true, origin: webOrigin,
		cookie: cookie.Value, access: access, body: `{"patient_id":22}`})
	if w.Code != http.StatusForbidden {
		t.Fatalf("direct switch status=%d", w.Code)
	}
}

func expectDirectMailboxes(mock sqlmock.Sqlmock, n int) {
	adultBirth := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		rr := sqlmock.NewRows([]string{
			"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "POCHTA", "EMAIL", "BIRTH_DATE", "NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
		})
		rr.AddRow(int64(11), "Profile", "", "", "a@example.com", "", adultBirth, 0, 0, "79990000000", "", "")
		rr.AddRow(int64(22), "Profile", "", "", "b@example.com", "", adultBirth, 0, 0, "79990000000", "", "")
		mock.ExpectQuery("PATIENTS").WillReturnRows(rr)
	}
}

func directOTPRequest(t *testing.T, e *webEnv) string {
	t.Helper()
	hashA := otp.HashCodeHMAC(webCode, e.cfg.OTP.HMACSecret)
	hashB := otp.HashCodeHMAC("000000", e.cfg.OTP.HMACSecret)
	groups, _ := json.Marshal([]otp.AddressGroup{
		{CodeHash: hashA, RecipientKey: otp.MailboxRecipientKey(e.cfg.OTP.HMACSecret, "a@example.com"), Candidates: []otp.CandidatesItem{{PatientID: 11, FullName: "Profile"}}},
		{CodeHash: hashB, RecipientKey: otp.MailboxRecipientKey(e.cfg.OTP.HMACSecret, "b@example.com"), Candidates: []otp.CandidatesItem{{PatientID: 22, FullName: "Profile"}}},
	})
	hashes, _ := json.Marshal([]string{hashA, hashB})
	rid, err := auth.NewJTI()
	if err != nil {
		t.Fatal(err)
	}
	repoOTP := otp.NewRepo(e.lite)
	if err := repoOTP.Create(context.Background(), otp.RequestRow{
		RequestID: rid, Phone: "79990000000", CodeHash: string(hashes), CandidatesJSON: string(groups),
		ExpiresAt: time.Now().Add(5 * time.Minute), Format: otp.FormatAddresses, IssuedMode: "prod", IssuedDelivery: "email",
	}); err != nil {
		t.Fatal(err)
	}
	if err := repoOTP.SetCandidates(context.Background(), rid, otp.DeliveryLock{
		CodeHash: string(hashes), CandidatesJSON: string(groups), AccessScope: otp.AccessScopeDirect,
		RecipientCount: 2, BaselineIDs: []int64{11, 22},
	}); err != nil {
		t.Fatal(err)
	}
	return rid
}
