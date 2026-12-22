package repo

import (
	"database/sql"
	"os"
	"strings"
	"testing"
)

func planVisit(id, doctor int64, stamp string) PlanningVisit {
	return PlanningVisit{
		PlanningID:   id,
		StartsAt:     stamp[:16],
		StartsAtFull: stamp,
		MedecinsID:   sql.NullInt64{Int64: doctor, Valid: true},
		ExamName:     "Осмотр",
	}
}

func chartVisit(id, doctor, planning int64, stamp, exam string) PlanningVisit {
	return PlanningVisit{
		PlanningID:   planning,
		MotconsuID:   id,
		StartsAt:     stamp[:16],
		StartsAtFull: stamp,
		MedecinsID:   sql.NullInt64{Int64: doctor, Valid: true},
		ExamName:     exam,
	}
}

func TestMergeChartVisits_DirectPlanningLinkKeepsPlanning(t *testing.T) {
	got := mergeChartVisits(
		[]PlanningVisit{planVisit(10, 1, "2026-10-13 10:00:00")},
		[]PlanningVisit{chartVisit(501, 1, 10, "2026-10-13 10:05:00", "Осмотр")},
	)
	if len(got) != 1 || got[0].PlanningID != 10 || got[0].MotconsuID != 501 {
		t.Fatalf("direct link must keep planning and attach chart: %+v", got)
	}
}

func TestMergeChartVisits_TimeWindowUniqueMatch(t *testing.T) {
	cases := []struct {
		name  string
		stamp string
		want  int
		mot   int64
	}{
		{"plus_2", "2026-10-13 10:02:00", 1, 501},
		{"minus_2", "2026-10-13 09:58:00", 1, 501},
		{"plus_29", "2026-10-13 10:29:00", 1, 501},
		{"minus_29", "2026-10-13 09:31:00", 1, 501},
		{"plus_30", "2026-10-13 10:30:00", 2, 0},
		{"minus_30", "2026-10-13 09:30:00", 1, 501},
	}
	for _, tc := range cases {
		got := mergeChartVisits(
			[]PlanningVisit{planVisit(10, 7, "2026-10-13 10:00:00")},
			[]PlanningVisit{chartVisit(501, 7, 0, tc.stamp, "Осмотр")},
		)
		if len(got) != tc.want {
			t.Fatalf("%s: n=%d want %d", tc.name, len(got), tc.want)
		}
		if tc.want == 1 && got[0].MotconsuID != tc.mot {
			t.Fatalf("%s: chart was not attached", tc.name)
		}
	}
}

func TestMergeChartVisits_DifferentDoctorOrAmbiguousStaySeparate(t *testing.T) {
	diffDoctor := mergeChartVisits(
		[]PlanningVisit{planVisit(10, 1, "2026-10-13 10:00:00")},
		[]PlanningVisit{chartVisit(501, 2, 0, "2026-10-13 10:02:00", "Осмотр")},
	)
	if len(diffDoctor) != 2 {
		t.Fatalf("different doctors must not merge: %+v", diffDoctor)
	}
	ambiguous := mergeChartVisits(
		[]PlanningVisit{planVisit(10, 1, "2026-10-13 10:00:00")},
		[]PlanningVisit{
			chartVisit(501, 1, 0, "2026-10-13 10:02:00", "Осмотр"),
			chartVisit(502, 1, 0, "2026-10-13 10:03:00", "Осмотр"),
		},
	)
	if len(ambiguous) != 3 {
		t.Fatalf("ambiguous charts must not auto-merge: %+v", ambiguous)
	}
	if ambiguous[0].MotconsuID != 0 && ambiguous[1].MotconsuID != 0 && ambiguous[2].MotconsuID != 0 {
		// planning row must stay without a guessed chart id
	}
	for _, row := range ambiguous {
		if row.PlanningID == 10 && row.MotconsuID != 0 {
			t.Fatalf("ambiguous match attached a chart: %+v", ambiguous)
		}
	}
}

func TestLabChartClassifier(t *testing.T) {
	if !isLabChart(0, "КДЛ результат") || !isLabChart(0, "Лабораторное исследование") {
		t.Fatal("lab model names must classify as laboratory")
	}
	if !isLabChart(92, "Осмотр") {
		t.Fatal("verified laboratory model ids must stay out of history")
	}
	if isLabChart(0, "Осмотр терапевта") || isLabChart(0, "Рентген") {
		t.Fatal("clinical charts must stay in history")
	}
	q := chartVisitsSQL() + historyYearsSQL()
	if !containsAll(q, "92", "10000028", "лаборат", "PATIENTS_ID") {
		t.Fatal("history SQL must use the verified laboratory model list and patient scope")
	}
}

func TestChartVisitsSQL_DropsDeletedAndUnpublished(t *testing.T) {
	q := chartVisitsSQL()
	if !containsAll(q, "'D'", "'X'", "PUBLISHED", "AUTO_PUBLIC", "'A'", "'W'") {
		t.Fatal("chart list must hide deleted and unpublished rows")
	}
	if strings.Contains(q, "CONS_STATUS") {
		t.Fatal("chart list must not publish by CONS_STATUS")
	}
}

func TestHistoryRangeSQL_UsesDateStyleSupportedByStand(t *testing.T) {
	q := chartVisitsSQL()
	if strings.Contains(q, "CONVERT(datetime, @from, 23)") || strings.Contains(q, "CONVERT(datetime, @to, 23)") {
		t.Fatal("chart window must not convert yyyy-mm-dd through datetime style 23")
	}
	if !containsAll(q, "CONVERT(date, @from, 23)", "CONVERT(date, @to, 23)") {
		t.Fatal("chart window must convert yyyy-mm-dd as date")
	}
	for _, name := range []string{"me_calendar.go", "me_study.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(src)
		if strings.Contains(text, "CONVERT(datetime, @from, 23)") || strings.Contains(text, "CONVERT(datetime, @to, 23)") {
			t.Fatalf("%s must not convert yyyy-mm-dd through datetime style 23", name)
		}
		if !strings.Contains(text, "CONVERT(date, @from, 23)") || !strings.Contains(text, "CONVERT(date, @to, 23)") {
			t.Fatalf("%s must convert yyyy-mm-dd as date", name)
		}
	}
}

func TestMergeChartVisits_AmbiguousDirectLinkStaysSeparate(t *testing.T) {
	got := mergeChartVisits(
		[]PlanningVisit{planVisit(10, 1, "2026-10-13 10:00:00")},
		[]PlanningVisit{
			chartVisit(501, 1, 10, "2026-10-13 10:01:00", "Осмотр"),
			chartVisit(502, 1, 10, "2026-10-13 10:02:00", "Осмотр"),
		},
	)
	if len(got) != 3 {
		t.Fatalf("ambiguous direct charts must stay visible: %+v", got)
	}
	for _, row := range got {
		if row.PlanningID == 10 && row.MotconsuID != 0 {
			t.Fatalf("ambiguous direct link attached a chart: %+v", got)
		}
	}
}

func TestChartPublicationSQL_IgnoresConsultStatus(t *testing.T) {
	if chartPublished("C", true, true) {
		t.Fatal("CONS_STATUS must not publish a chart")
	}
	q := chartVisitsSQL() + historyYearsSQL()
	if !containsAll(q, "AUTO_PUBLIC", "PUBLISHED", "'A'", "'W'") {
		t.Fatal("history SQL must use the shared publication gate")
	}
	if containsAll(q, "CONS_STATUS") {
		t.Fatal("history SQL must not treat CONS_STATUS as publication")
	}
}

func containsAll(src string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(src, p) {
			return false
		}
	}
	return true
}
