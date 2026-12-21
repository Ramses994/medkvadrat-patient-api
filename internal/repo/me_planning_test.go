package repo

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPlanningVisitState(t *testing.T) {
	loc := time.FixedZone("MSK", 3*3600)
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, loc)
	if got := PlanningVisitState(0, 0, "2026-10-22 15:00:00", now, false); got != "scheduled" {
		t.Fatalf("future: %s", got)
	}
	if got := PlanningVisitState(1, 0, "2026-10-22 15:00:00", now, false); got != "warned_absent" {
		t.Fatalf("cancelled: %s", got)
	}
	if got := PlanningVisitState(0, 1, "2026-10-01 09:00:00", now, false); got != "attended" {
		t.Fatalf("arrived: %s", got)
	}
	if got := PlanningVisitState(0, 0, "2026-10-01 09:00:00", now, false); got != "not_marked" {
		t.Fatalf("past unmarked: %s", got)
	}
	if got := PlanningVisitState(0, 0, "2099-01-01 10:00:00", now, true); got != "waitlist" {
		t.Fatalf("future waitlist: %s", got)
	}
	if got := PlanningVisitState(0, 0, "2020-01-01 10:00:00", now, true); got != "not_marked" {
		t.Fatalf("past waitlist exam: %s", got)
	}
}

func TestPlanningVisitState_SecondsMatchSQLWindow(t *testing.T) {
	loc := time.FixedZone("MSK", 3*3600)
	start := "2026-11-05 12:30:00"
	at := time.Date(2026, 11, 5, 12, 30, 15, 0, loc)
	if got := PlanningVisitState(0, 0, start, at, false); got != "not_marked" {
		t.Fatalf("12:30:00 at 12:30:15: %s", got)
	}
	if got := PlanningVisitState(0, 1, start, at, false); got != "attended" {
		t.Fatalf("arrived inside the minute: %s", got)
	}
	before := time.Date(2026, 11, 5, 12, 29, 59, 0, loc)
	if got := PlanningVisitState(0, 0, start, before, false); got != "scheduled" {
		t.Fatalf("12:30:00 at 12:29:59: %s", got)
	}
	bound := at.In(moscowLocation()).Format(mssqlReminderBoundLayout)
	if bound != "2026-11-05T12:30:15" {
		t.Fatalf("sql now bound = %s", bound)
	}
}

func TestPlanningBranch(t *testing.T) {
	name, addr, ok := PlanningBranch(3, "Куркино")
	if !ok || name != "Куркино" || addr == nil || *addr != "г. Москва, ул. Ландышевая, 14к1" {
		t.Fatalf("known: %q %v %v", name, addr, ok)
	}
	name, addr, ok = PlanningBranch(999, "Филиал X")
	if !ok || name != "Филиал X" || addr != nil {
		t.Fatalf("unknown: %q %v", name, addr)
	}
	if _, _, ok = PlanningBranch(0, ""); ok {
		t.Fatal("missing branch must be absent")
	}
}

func TestPlanningSQL_NoSubjectName_StringNow(t *testing.T) {
	b, err := os.ReadFile("me_planning.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if strings.Contains(src, "PL_SUBJ.NAME") || strings.Contains(src, "ps.NAME") {
		t.Fatal("PL_SUBJ.NAME must not be selected")
	}
	if !strings.Contains(src, "CONVERT(datetime, @now, 126)") {
		t.Fatal("now bound must be CONVERT style 126")
	}
	if !strings.Contains(src, "visitAnchorExpr") {
		t.Fatal("history display and sort must use the shared booking clock")
	}
	if strings.Contains(src, "fmt.Sprintf(planningVisitSelect") || strings.Contains(src, "SELECT TOP (%d)") {
		t.Fatal("TOP limit must not be fmt-formatted over HEURE % 100")
	}
	if strings.Contains(src, "CONVERT(varchar(19), p.DATE_START, 120)") {
		t.Fatal("DATE_START alone must not be scanned; NULL breaks the history list")
	}
	if !strings.Contains(src, "p.PL_SUBJ_ID") || !strings.Contains(src, "p.PL_EXAM_ID") {
		t.Fatal("appt version needs PL_SUBJ_ID and PL_EXAM_ID")
	}
	if strings.Contains(src, `sql.Named("now", now)`) {
		t.Fatal("@now must be a wall-clock string, not time.Time")
	}
	if !strings.Contains(src, "m.PATRONYME") {
		t.Fatal("doctor name includes patronymic")
	}
	if SQLLooksMutating(src) {
		t.Fatal("planning read SQL must be SELECT-only")
	}
}

func TestPlanningSQL_KeepsHeureModuloAndLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sql   string
		limit string
	}{
		{name: "appointments_upcoming", limit: "200"},
		{name: "appointments_past", limit: "2000"},
		{name: "visits", limit: "5000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q string
			var err error
			switch tc.name {
			case "appointments_upcoming":
				q, err = planningAppointmentsSQL("upcoming")
			case "appointments_past":
				q, err = planningAppointmentsSQL("past")
			default:
				q = planningVisitsSQL()
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(q, "SELECT TOP ("+tc.limit+")") {
				t.Fatalf("missing TOP (%s): %s", tc.limit, q)
			}
			if !strings.Contains(q, "p.HEURE % 100") {
				t.Fatalf("HEURE modulo must stay intact: %s", q)
			}
			if strings.Contains(q, "%!)(MISSING)") || strings.Contains(q, "%!(EXTRA") {
				t.Fatalf("fmt verb leak in SQL: %s", q)
			}
			if strings.Count(q, "p.HEURE % 100") < 1 {
				t.Fatal("expected HEURE % 100 in the booking clock")
			}
		})
	}
	if _, err := planningAppointmentsSQL("bad"); err == nil {
		t.Fatal("invalid kind must fail")
	}
}

func TestPlanningVisitsSQL_HistoryFilters(t *testing.T) {
	q := planningVisitsSQL()
	checks := []struct {
		class string
		frag  string
	}{
		{"cancelled", "ISNULL(p.CANCELLED, 0) = 0"},
		{"doctor", "ps.MEDECINS_ID IS NOT NULL"},
		{"waitlist_name", "NOT LIKE N'%ожидан%'"},
		{"arrived", "PATIENT_ARRIVEE"},
		{"status", "ISNULL(p.STATUS, 0) = 0"},
	}
	for i, c := range checks {
		if !strings.Contains(q, c.frag) {
			t.Fatalf("history_filter_missing class=%s check=%d", c.class, i+1)
		}
	}
	vr := `
WHERE p.PLANNING_ID = @id
  AND p.PATIENTS_ID = @pid` + planningHistoryVisibilitySQL()
	for i, c := range checks {
		if !strings.Contains(vr, c.frag) {
			t.Fatalf("visit_result_filter_missing class=%s check=%d", c.class, i+1)
		}
	}
}

func TestPlanningVisits_NullDateStartKeepsList(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{
		"PLANNING_ID", "STARTS_AT", "STARTS_AT_FULL", "DURATION_MIN", "CANCELLED", "ARRIVED",
		"BRANCH_ID", "BRANCH_CODE", "MEDECINS_ID", "NOM", "PRENOM", "PATRONYME", "PL_SUBJ_ID", "PL_EXAM_ID", "EXAM_WEB_NAME", "EXAM_NAME",
	}
	// One row has a resolved anchor; the other has DATE_START NULL and no usable HEURE → SQL NULL.
	mock.ExpectQuery(`(?s)FROM PLANNING p[\s\S]*PATIENT_ARRIVEE`).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(int64(10), "2026-06-01 10:00", "2026-06-01 10:00:00", 30, int64(0), int64(1),
			int64(106), "К", int64(1), "П", "П", "", int64(1), int64(2), "", "Терапия").
		AddRow(int64(11), nil, nil, 20, int64(0), int64(1),
			int64(106), "К", int64(1), "П", "П", "", int64(1), int64(2), "", "Терапия"))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "STARTS_AT", "STARTS_AT_FULL", "MEDECINS_ID", "NOM", "PRENOM", "PATRONYME", "EXAM_NAME", "PLANNING_ID",
	}))
	r := &MeRepo{db: db}
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)
	got, err := r.PlanningVisits(context.Background(), 7, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].PlanningID != 10 || got[1].PlanningID != 11 {
		t.Fatalf("both visits must stay in the list: %+v", got)
	}
	if got[0].StartsAt == "" || got[1].StartsAt != "" || got[1].StartsAtFull != "" {
		t.Fatalf("null DATE_START must scan as empty clocks, not fail: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
