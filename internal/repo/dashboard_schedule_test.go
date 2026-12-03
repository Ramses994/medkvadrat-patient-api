package repo

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestBuildDashboardSchedule_OrderAndOverlay(t *testing.T) {
	rows := []DashboardPlanningRow{
		{PlanningID: 1, PatientName: "Иванов", DoctorName: "Доктор", BranchID: 3, BranchCode: "Куркино", Time: "10:00", Status: 0, ApptVersion: "v1"},
		{PlanningID: 2, PatientName: "Петров", DoctorName: "Врач", BranchID: 106, BranchCode: "Каширка", Time: "09:00", Status: 0, ApptVersion: "v1"},
		{PlanningID: 3, PatientName: "Сидоров", DoctorName: "Эксперт", BranchID: 496, BranchCode: "Куркино 2 (взр.)", Time: "11:30", Status: 1, ApptVersion: "v1"},
	}
	overlay := map[int64]ConfirmationOverlay{1: {Status: "confirmed", Version: "v1"}, 3: {Status: "declined", Version: "v1"}}

	got := BuildDashboardSchedule(time.Date(2026, 6, 26, 0, 0, 0, 0, time.UTC), rows, overlay)

	if got.Date != "2026-06-26" {
		t.Fatalf("date=%q", got.Date)
	}
	if len(got.Branches) != 3 {
		t.Fatalf("branches=%d", len(got.Branches))
	}
	wantOrder := []int{106, 3, 496}
	for i, wantID := range wantOrder {
		if got.Branches[i].BranchID != wantID {
			t.Fatalf("branch[%d] id=%d want %d", i, got.Branches[i].BranchID, wantID)
		}
	}

	// Каширка — no overlay
	if got.Branches[0].Appointments[0].Confirmation != nil {
		t.Fatal("expected null confirmation")
	}
	// Куркино — confirmed
	if got.Branches[1].Appointments[0].Confirmation == nil || *got.Branches[1].Appointments[0].Confirmation != "confirmed" {
		t.Fatalf("confirmation=%v", got.Branches[1].Appointments[0].Confirmation)
	}
	// Куркино 2 — declined + short name
	if got.Branches[2].Name != "Куркино 2" {
		t.Fatalf("name=%q", got.Branches[2].Name)
	}
	if got.Branches[2].Appointments[0].Confirmation == nil || *got.Branches[2].Appointments[0].Confirmation != "declined" {
		t.Fatalf("confirmation=%v", got.Branches[2].Appointments[0].Confirmation)
	}
}

func TestBuildDashboardSchedule_StaleVersion(t *testing.T) {
	rows := []DashboardPlanningRow{
		{PlanningID: 1, PatientName: "Иванов", BranchID: 106, BranchCode: "Каширка", Time: "09:00", ApptVersion: "new"},
	}
	overlay := map[int64]ConfirmationOverlay{1: {Status: "confirmed", Version: "old"}}
	got := BuildDashboardSchedule(time.Date(2026, 6, 26, 0, 0, 0, 0, time.UTC), rows, overlay)
	appt := got.Branches[0].Appointments[0]
	if appt.Confirmation != nil {
		t.Fatal("stale confirmation must not be shown as current")
	}
	if appt.ConfirmationHint != ConfirmationUnknownVersionHint {
		t.Fatalf("hint=%q", appt.ConfirmationHint)
	}
}

func TestBuildDashboardSchedule_EmptyDay(t *testing.T) {
	got := BuildDashboardSchedule(time.Date(2026, 6, 27, 0, 0, 0, 0, time.UTC), nil, nil)
	if len(got.Branches) != 3 {
		t.Fatalf("branches=%d", len(got.Branches))
	}
	for _, b := range got.Branches {
		if len(b.Appointments) != 0 {
			t.Fatalf("branch %d has appointments", b.BranchID)
		}
		if b.Name == "" {
			t.Fatalf("branch %d missing name", b.BranchID)
		}
	}
}

func TestBuildDashboardSchedule_EmptyVersionIsGray(t *testing.T) {
	rows := []DashboardPlanningRow{
		{PlanningID: 1, PatientName: "Иванов", BranchID: 106, BranchCode: "Каширка", Time: "09:00", ApptVersion: "new"},
	}
	overlay := map[int64]ConfirmationOverlay{1: {Status: "confirmed", Version: ""}}
	got := BuildDashboardSchedule(time.Date(2026, 6, 26, 0, 0, 0, 0, time.UTC), rows, overlay)
	appt := got.Branches[0].Appointments[0]
	if appt.Confirmation != nil {
		t.Fatal("unknown version must not apply confirmation")
	}
	if appt.ConfirmationHint != ConfirmationUnknownVersionHint {
		t.Fatalf("hint=%q", appt.ConfirmationHint)
	}
	counts := DashboardConfirmationCounts(got.Branches)
	if counts["confirmed"] != 0 || counts["pending"] != 0 {
		t.Fatalf("gray answer must not enter придёт/не придёт counters: %v", counts)
	}
}

func TestDashboardConfirmationCountsSkipWaitlist(t *testing.T) {
	rows := []DashboardPlanningRow{
		{PlanningID: 1, PatientName: "A", BranchID: 106, BranchCode: "Каширка", Time: "09:00", ApptVersion: "v1"},
		{PlanningID: 2, PatientName: "B", BranchID: 106, BranchCode: "Каширка", Time: "09:10", IsWaitlist: true, ApptVersion: "v1"},
		{PlanningID: 3, PatientName: "C", BranchID: 106, BranchCode: "Каширка", Time: "09:20", ApptVersion: "v1"},
	}
	overlay := map[int64]ConfirmationOverlay{
		1: {Status: "confirmed", Version: "v1"},
		2: {Status: "confirmed", Version: "v1"},
		3: {Status: "declined", Version: "v1"},
	}
	got := BuildDashboardSchedule(time.Date(2026, 6, 26, 0, 0, 0, 0, time.UTC), rows, overlay)
	if !got.Branches[0].Appointments[1].IsWaitlist {
		t.Fatal("waitlist flag must be copied")
	}
	counts := DashboardConfirmationCounts(got.Branches)
	if counts["confirmed"] != 1 || counts["declined"] != 1 || counts["pending"] != 0 {
		t.Fatalf("counts=%v (waitlist must not increment придёт/не придёт/нет ответа)", counts)
	}
}

func TestBuildDashboardSchedule_SameDaySiblings(t *testing.T) {
	rows := []DashboardPlanningRow{
		{PlanningID: 2, PatientID: 7, PatientPhone: "7900", PatientName: "Иванов", DoctorName: "Врач Б", BranchID: 3, BranchCode: "Куркино", Time: "11:00"},
		{PlanningID: 1, PatientID: 7, PatientPhone: "7900", PatientName: "Иванов", DoctorName: "Врач А", BranchID: 106, BranchCode: "Каширка", Time: "09:00"},
		{PlanningID: 3, PatientID: 8, PatientName: "Петров", DoctorName: "Врач В", BranchID: 106, BranchCode: "Каширка", Time: "10:00"},
		{PlanningID: 4, PatientID: 7, PatientName: "Иванов", DoctorName: "Врач Г", BranchID: 496, BranchCode: "Куркино 2", Time: "08:30"},
	}
	got := BuildDashboardSchedule(time.Date(2026, 6, 26, 0, 0, 0, 0, time.UTC), rows, nil)
	kash := got.Branches[0].Appointments
	if len(kash) != 2 {
		t.Fatalf("kashirka=%d", len(kash))
	}
	if kash[0].PatientPhone != "7900" || kash[0].PatientID != 7 {
		t.Fatalf("phone/id %+v", kash[0])
	}
	if len(kash[0].OtherAppointments) != 2 || kash[0].OtherAppointments[0].PlanningID != 4 || kash[0].OtherAppointments[0].Time != "08:30" || kash[0].OtherAppointments[0].BranchID != 496 {
		t.Fatalf("siblings=%+v", kash[0].OtherAppointments)
	}
	if kash[0].OtherAppointments[1].PlanningID != 2 || kash[0].OtherAppointments[1].DoctorName != "Врач Б" {
		t.Fatalf("second sibling=%+v", kash[0].OtherAppointments[1])
	}
	if len(kash[1].OtherAppointments) != 0 {
		t.Fatalf("stranger siblings=%+v", kash[1].OtherAppointments)
	}
	kurkino := got.Branches[1].Appointments[0]
	if len(kurkino.OtherAppointments) != 2 || kurkino.OtherAppointments[0].PlanningID != 4 {
		t.Fatalf("kurkino siblings=%+v", kurkino.OtherAppointments)
	}
}

func TestDashboardConfirmationCountsIgnoreCallMark(t *testing.T) {
	rows := []DashboardPlanningRow{
		{PlanningID: 1, PatientID: 1, PatientName: "A", BranchID: 106, BranchCode: "Каширка", Time: "09:00", ApptVersion: "v1"},
	}
	got := BuildDashboardSchedule(time.Date(2026, 6, 26, 0, 0, 0, 0, time.UTC), rows, nil)
	got.Branches[0].Appointments[0].CallMark = &DashboardCallMark{Mark: "reached", Version: 2}
	if got.Branches[0].Appointments[0].Confirmation != nil {
		t.Fatal("call mark must stay off the MAX confirmation")
	}
	counts := DashboardConfirmationCounts(got.Branches)
	if counts["pending"] != 1 || counts["confirmed"] != 0 {
		t.Fatalf("counts=%v", counts)
	}
}

func TestDashboardScheduleSQL_PhoneAndSelectOnly(t *testing.T) {
	q, _ := dashboardScheduleSQL(nil)
	if SQLLooksMutating(q) {
		t.Fatal("dashboard schedule SQL must stay SELECT-only")
	}
	want := "COALESCE(NULLIF(LTRIM(RTRIM(pt.MOBIL_TELEFON)),''), NULLIF(LTRIM(RTRIM(pt.TEL)),''), NULLIF(LTRIM(RTRIM(pt.RAB_TEL)),''), '')"
	if !strings.Contains(q, want) || !strings.Contains(q, "p.PATIENTS_ID") || !strings.Contains(q, "ps.MEDECINS_ID") {
		t.Fatalf("phone/patient/doctor columns missing: %s", q)
	}
	if !strings.Contains(q, "ISNULL(p.STATUS,0) = 0") {
		t.Fatal("dashboard schedule must exclude deleted STATUS<>0 rows")
	}
}

func TestDashboardScheduleSQL_ExcludesDeletedStatus(t *testing.T) {
	q, _ := dashboardScheduleSQL(nil)
	if !strings.Contains(q, "ISNULL(p.CANCELLED,0) = 0") || !strings.Contains(q, "ISNULL(p.STATUS,0) = 0") {
		t.Fatalf("active-row predicate missing: %s", q)
	}
}

func TestDashboardPlanningRows_ScansPhoneAndPatient(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{
		"PLANNING_ID", "PATIENTS_ID", "PHONE",
		"PNOM", "PPRENOM", "PPAT", "DOCTOR_ID", "DNOM", "DPRENOM", "DPAT",
		"WEB", "EXAM", "IS_WAITLIST", "BRANCH_ID", "BRANCH_CODE", "TIME_HHMM", "STATUS",
		"PL_SUBJ_ID", "PL_EXAM_ID", "DATE_START_FULL",
	}
	row := []driver.Value{
		int64(15), int64(42), "79991112233",
		"Иванов", "Иван", "Иванович", int64(501), "Петров", "Пётр", "",
		"", "Приём", int64(0), int64(106), "Каширка", "09:05:00", int64(0),
		int64(8), int64(9), "2026-06-26 09:05:00",
	}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(row...))
	got, err := DashboardPlanningRows(context.Background(), db, time.Date(2026, 6, 26, 0, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("rows=%d", len(got))
	}
	if got[0].PatientID != 42 || got[0].PatientPhone != "79991112233" || got[0].Time != "09:05" || got[0].DoctorID != 501 {
		t.Fatalf("%+v", got[0])
	}
	if got[0].PatientName != "Иванов Иван Иванович" {
		t.Fatalf("name=%q", got[0].PatientName)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeHHMM(t *testing.T) {
	if got := normalizeHHMM("19:30:00"); got != "19:30" {
		t.Fatalf("got %q", got)
	}
}
