package handler

import (
	"testing"
	"time"
)

func TestFormatStudyDate_MidnightVsFirstMinute(t *testing.T) {
	midnight := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	got := formatStudyDate(&midnight)
	if got == nil || *got != "2024-06-01" {
		t.Fatal("midnight_check=1")
	}
	firstMin := time.Date(2024, 6, 1, 0, 1, 0, 0, time.UTC)
	got = formatStudyDate(&firstMin)
	if got == nil || *got != "2024-06-01T00:01:00" {
		t.Fatal("first_minute_check=2")
	}
	afternoon := time.Date(2024, 6, 1, 14, 30, 45, 0, time.UTC)
	got = formatStudyDate(&afternoon)
	if got == nil || *got != "2024-06-01T14:30:45" {
		t.Fatal("afternoon_check=3")
	}
	if formatStudyDate(nil) != nil {
		t.Fatal("nil_check=4")
	}
}
