package handler

import (
	"testing"
	"time"
)

func TestParseVisitWindow_DefaultAllYears(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	from, to, err := parseVisitWindow("", "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if from.Year() > 1900 {
		t.Fatalf("default from year=%d", from.Year())
	}
	if to.Format("2006-01-02") != "2026-12-21" {
		t.Fatalf("to=%s", to.Format("2006-01-02"))
	}
}

func TestParseVisitWindow_YearFilter(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	from, to, err := parseVisitWindow("", "", "2020", now)
	if err != nil {
		t.Fatal(err)
	}
	if from.Format("2006-01-02") != "2020-01-01" || to.Format("2006-01-02") != "2020-12-31" {
		t.Fatalf("year window %s..%s", from.Format("2006-01-02"), to.Format("2006-01-02"))
	}
}

func TestParseVisitWindow_RejectsOverThreeYearsGone(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	from, to, err := parseVisitWindow("2018-01-01", "2026-12-21", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if from.Year() != 2018 || to.Year() != 2026 {
		t.Fatalf("span %d..%d", from.Year(), to.Year())
	}
}

func TestParseVisitWindow_BadYear(t *testing.T) {
	now := time.Now()
	if _, _, err := parseVisitWindow("", "", "20", now); err == nil {
		t.Fatal("short year must fail")
	}
}
