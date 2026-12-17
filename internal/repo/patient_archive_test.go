package repo

import (
	"context"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPatientNotArchivedSQL(t *testing.T) {
	const want = "ISNULL(ARCHIVE,0)=0 AND ISNULL(ARHIV_KASHIRKA,0)=0 AND ISNULL(ARHIV_KURKINO,0)=0"
	if patientNotArchivedSQL() != want {
		t.Fatal("archive_sql")
	}
}

func TestPhoneQueriesExcludeArchivedCards(t *testing.T) {
	cases := []string{"otp", "search", "pilot"}
	for _, kind := range cases {
		t.Run(kind, func(t *testing.T) {
			var gotSQL string
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(
				func(_, actual string) error {
					gotSQL = actual
					return nil
				},
			)))
			if err != nil {
				t.Fatal("class=sqlmock")
			}
			t.Cleanup(func() { _ = db.Close() })
			r := &PatientRepo{db: db}
			switch kind {
			case "otp":
				mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
					"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "POCHTA", "EMAIL", "BIRTH_DATE",
					"NOT_SEND_MAILING_SMS", "SEND_AUTO_EMAIL", "MOBIL_TELEFON", "TEL", "RAB_TEL",
				}).AddRow(2, "Active", "", "", "", "", nil, 0, 0, "79265906994", "", ""))
				got, qerr := r.OTPPatientsByPhone(context.Background(), "79265906994")
				if qerr != nil || len(got) != 1 || got[0].PatientID != 2 {
					t.Fatalf("class=otp n=%d err=%t", len(got), qerr != nil)
				}
			case "search":
				mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
					"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "PHONE", "BIRTH_DATE", "MOBIL_TELEFON", "TEL", "RAB_TEL",
				}).AddRow(2, "Active", "", "", "79265906994", nil, "79265906994", "", ""))
				got, qerr := r.SearchByPhone(context.Background(), "79265906994")
				if qerr != nil || len(got) != 1 || got[0].PatientID != 2 {
					t.Fatalf("class=search n=%d err=%t", len(got), qerr != nil)
				}
			case "pilot":
				mock.ExpectQuery("PATIENTS").WillReturnRows(sqlmock.NewRows([]string{
					"PATIENTS_ID", "NOM", "PRENOM", "PATRONYME", "NE_LE", "MOBIL_TELEFON", "TEL", "RAB_TEL",
				}).AddRow(2, "Active", "", "", nil, "79265906994", "", ""))
				got, qerr := r.PilotPatientsByPhone(context.Background(), "79265906994")
				if qerr != nil || len(got) != 1 || got[0].PatientID != 2 {
					t.Fatalf("class=pilot n=%d err=%t", len(got), qerr != nil)
				}
			default:
				t.Fatal("class=kind")
			}
			if !strings.Contains(gotSQL, patientNotArchivedSQL()) {
				t.Fatal("archive_predicate")
			}
			if !strings.Contains(gotSQL, "LIKE") {
				t.Fatal("phone_predicate")
			}
		})
	}
}
