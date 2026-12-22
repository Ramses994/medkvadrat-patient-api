package repo

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestLoadChartStudyForms_KeepsConclusionWithoutSourceColumn(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM DATA198 d[\s\S]*d\.PATIENTS_ID = @pid[\s\S]*m\.PATIENTS_ID = @pid`).
		WillReturnRows(sqlmock.NewRows([]string{"KIND", "DENTAL"}))
	mock.ExpectQuery(`(?s)FROM DATA209 d[\s\S]*d\.PATIENTS_ID = @pid[\s\S]*m\.PATIENTS_ID = @pid`).
		WillReturnRows(sqlmock.NewRows([]string{"METHOD", "ORGAN", "PROTOCOL", "CONCLUSION", "NOTE"}).
			AddRow([]byte("метод"), "область", "протокол", []byte("итог"), "заметка").
			AddRow("метод", "область", "протокол", "итог", "заметка"))

	got, err := loadChartStudyFormsDB(context.Background(), db, 22, 501)
	if err != nil {
		t.Fatal(err)
	}
	if got.Conclusion == "" || got.Protocol == "" {
		t.Fatal("filled study form must stay visible without a source chart column")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStudyFormSQL_OwnerChecksAndNoSourceRequirement(t *testing.T) {
	if strings.Contains(referralConclusionSQL, "SOURCE_MOTCONSU") {
		t.Fatal("conclusion lookup must not require a source chart column")
	}
	if !containsAll(referralConclusionSQL, "p.PATIENTS_ID = @pid", "m.PATIENTS_ID = p.PATIENTS_ID", "d.PATIENTS_ID = p.PATIENTS_ID", "DATA209_ID", "PUBLISHED") {
		t.Fatal("referral conclusion must re-check every owner hop")
	}
}

func TestAttachReferralConclusions_DedupsAnswerRows(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM PATDIREC p[\s\S]*MOTCONSU_RESP_ID[\s\S]*DATA209`).
		WillReturnRows(sqlmock.NewRows([]string{"PATDIREC_ID", "DATA209_ID", "ZAKLYHENIE"}).
			AddRow(int64(100), int64(9), "итог").
			AddRow(int64(100), int64(9), "итог"))
	got, err := attachReferralConclusions(context.Background(), db, 22, []VisitReferral{{PatdirecID: 100, Text: "направление"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ResultText == "" {
		t.Fatal("owned conclusion must attach once")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestChartVisits_HidesUnpublishedAndLabRows(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).
		WillReturnRows(sqlmock.NewRows(chartVisitCols()).
			AddRow(int64(501), "2026-10-13 10:00", "2026-10-13 10:00:00", int64(9), "Врач", "Имя", "", "Осмотр", nil, int64(3), "A", int64(0), int64(0)).
			AddRow(int64(502), "2026-10-13 11:00", "2026-10-13 11:00:00", int64(9), "Врач", "Имя", "", "Лаборатория", nil, int64(92), "A", int64(1), int64(0)).
			AddRow(int64(503), "2026-10-13 12:00", "2026-10-13 12:00:00", int64(9), "Врач", "Имя", "", "Осмотр", nil, int64(3), "D", int64(1), int64(0)).
			AddRow(int64(504), "2026-10-13 13:00", "2026-10-13 13:00:00", int64(9), "Врач", "Имя", "", "Осмотр", nil, int64(3), "W", int64(1), int64(0)))
	r := &MeRepo{db: db}
	from := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	got, err := r.chartVisits(context.Background(), 22, from, from)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MotconsuID != 504 {
		t.Fatalf("only the published clinical chart must remain: n=%d", len(got))
	}
}
