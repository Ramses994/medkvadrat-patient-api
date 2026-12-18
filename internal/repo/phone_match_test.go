package repo

import (
	"context"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestNormalizePhone_CountryCode(t *testing.T) {
	const want = "79265906994"
	for _, raw := range []string{"+47 1234 5678", "+4712345678", "+1 926 590-69-94", "0079265906994"} {
		if got := NormalizePhone(raw); got != "" {
			t.Fatalf("%q normalized to %q", raw, got)
		}
	}
	for _, raw := range []string{"+7 (926) 590-69-94", "8 926 590 69 94", "9265906994"} {
		if got := NormalizePhone(raw); got != want {
			t.Fatalf("%q = %q", raw, got)
		}
	}
}

func TestPhoneSearch_ForeignCountryCodeDoesNotMatch(t *testing.T) {
	for _, search := range []bool{true, false} {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		r := &PatientRepo{db: db}
		if search {
			mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
				"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "PHONE", "BIRTH_DATE", "MOBIL_TELEFON", "TEL", "RAB_TEL",
			}).AddRow(1, "Чужой", "", "", "+47 1234 5678", nil, "+47 1234 5678", "", ""))
			got, err := r.SearchByPhone(context.Background(), "74712345678")
			if err != nil || len(got) != 0 {
				t.Fatalf("search %+v err=%v", got, err)
			}
		} else {
			mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
				"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "POCHTA", "EMAIL", "BIRTH_DATE", "NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
			}).AddRow(1, "Чужой", "", "", "", "", nil, 0, 0, "+47 1234 5678", "", ""))
			got, err := r.OTPPatientsByPhone(context.Background(), "74712345678")
			if err != nil || len(got) != 0 {
				t.Fatalf("otp %+v err=%v", got, err)
			}
		}
		db.Close()
	}
}

func TestContactPhones_UniqueNormalized(t *testing.T) {
	got := contactPhones(
		"8 (999) 000-00-11",
		"89990000022 / +1 999 000 0033",
		"8-999-000-00-22",
	)
	want := []string{"79990000011", "79990000022"}
	if len(got) != len(want) {
		t.Fatalf("phones n=%d", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("phones mismatch i=%d", i)
		}
	}
	if len(contactPhones("", "not-a-number", "+1 999 000 0011")) != 0 {
		t.Fatal("invalid parts kept")
	}
}

func TestSearchByPhone_ReturnsContactPhones(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := &PatientRepo{db: db}
	mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
		"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "PHONE", "BIRTH_DATE", "MOBIL_TELEFON", "TEL", "RAB_TEL",
	}).AddRow(101, "Тест", "Тест", "", "89990000011", nil, "8 (999) 000-00-11", "89990000022 / +1 999 000 0033", "8-999-000-00-22"))
	got, err := r.SearchByPhone(context.Background(), "79990000011")
	if err != nil {
		t.Fatalf("search_class=%t", err != nil)
	}
	if len(got) != 1 || got[0].PatientID != 101 {
		n := len(got)
		t.Fatalf("patients n=%d", n)
	}
	want := []string{"79990000011", "79990000022"}
	if len(got[0].Phones) != len(want) {
		t.Fatalf("phones n=%d", len(got[0].Phones))
	}
	for i := range want {
		if got[0].Phones[i] != want[i] {
			t.Fatalf("phones mismatch i=%d", i)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPhoneMatch_ExactNormalizedNumber(t *testing.T) {
	const want = "79265906994"
	cases := []struct {
		name   string
		mobile string
		tel    string
		work   string
		match  bool
	}{
		{name: "foreign prefix", mobile: "+1 926 590-69-94", match: false},
		{name: "parentheses", mobile: "8 (926) 590-69-94", match: true},
		{name: "list in one field", tel: "89265906994, 84951234567", match: true},
		{name: "extra digit", mobile: "792659069941", match: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasPhone(tc.mobile, tc.tel, tc.work, want); got != tc.match {
				t.Fatalf("match=%v want %v", got, tc.match)
			}
		})
	}
	if HasPhone("8 (926) 590-69-94", "", "", "") {
		t.Fatal("empty query matched")
	}
}

func TestPhoneSearch_KeepsOnlyExactMatches(t *testing.T) {
	assertFiltered(t, true)
	assertFiltered(t, false)
}

func assertFiltered(t *testing.T, search bool) {
	t.Helper()
	var gotSQL string
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(
		func(_, actual string) error {
			gotSQL = actual
			return nil
		},
	)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := &PatientRepo{db: db}
	if search {
		mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
			"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "PHONE", "BIRTH_DATE", "MOBIL_TELEFON", "TEL", "RAB_TEL",
		}).AddRow(1, "Чужой", "", "", "+1 926 590-69-94", nil, "+1 926 590-69-94", "", "").
			AddRow(2, "Скобки", "Иван", "Иванович", "8 (926) 590-69-94", nil, "8 (926) 590-69-94", "", "").
			AddRow(3, "Список", "", "", "89265906994, 84951234567", nil, "", "89265906994, 84951234567", "").
			AddRow(4, "Длинный", "", "", "792659069941", nil, "792659069941", "", ""))
		got, err := r.SearchByPhone(context.Background(), "79265906994")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].PatientID != 2 || got[1].PatientID != 3 {
			t.Fatalf("%+v", got)
		}
		if got[0].Phone != "8 (926) 590-69-94" {
			t.Fatalf("display phone=%q", got[0].Phone)
		}
		if got[0].FullName != "Скобки Иван Иванович" {
			t.Fatalf("full_name=%q", got[0].FullName)
		}
	} else {
		mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
			"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "POCHTA", "EMAIL", "BIRTH_DATE", "NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
		}).AddRow(1, "Чужой", "", "", "", "", nil, 0, 0, "+1 926 590-69-94", "", "").
			AddRow(2, "Скобки", "Иван", "Иванович", "", "", nil, 0, 0, "8 (926) 590-69-94", "", "").
			AddRow(3, "Список", "", "", "", "", nil, 0, 0, "", "89265906994, 84951234567", "").
			AddRow(4, "Длинный", "", "", "", "", nil, 0, 0, "792659069941", "", ""))
		got, err := r.OTPPatientsByPhone(context.Background(), "79265906994")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].PatientID != 2 || got[1].PatientID != 3 {
			t.Fatalf("%+v", got)
		}
		if got[0].FullName != "Скобки Иван Иванович" {
			t.Fatalf("otp full_name=%q", got[0].FullName)
		}
	}
	if !strings.Contains(gotSQL, "),'.','')") && !strings.Contains(gotSQL, ").',''") {
		if !strings.Contains(gotSQL, "'.',''") || !strings.Contains(gotSQL, "')',''") {
			t.Fatalf("replace chain = %s", gotSQL)
		}
	}
	if !strings.Contains(gotSQL, "LIKE") || !strings.Contains(gotSQL, "ORDER BY PATIENTS_ID") {
		t.Fatalf("query = %s", gotSQL)
	}
	if search && !strings.Contains(gotSQL, "NE_LE") {
		t.Fatalf("birth column missing: %s", gotSQL)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
