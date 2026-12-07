package repo

import (
	"os"
	"strings"
	"testing"
)

func TestChartEmail_PrefersChartMailbox(t *testing.T) {
	if got := ChartEmail("card@example.test", "legacy@example.test"); got != "card@example.test" {
		t.Fatalf("got %s", got)
	}
	if got := ChartEmail("  ", "legacy@example.test"); got != "legacy@example.test" {
		t.Fatalf("legacy got %s", got)
	}
	if got := ChartEmail("not an email", "also bad"); got != "" {
		t.Fatalf("invalid got %s", got)
	}
	if got := ChartEmail("a@b", "ok@example.test"); got != "ok@example.test" {
		t.Fatalf("short local fallback got %s", got)
	}
}

func TestPatientSQL_ReadsChartMailboxWithoutFunction(t *testing.T) {
	for _, name := range []string{"patient.go", "me.go"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if !strings.Contains(text, "ELEKTRONNAYA_POCHTA") {
			t.Fatalf("%s must read the chart mailbox", name)
		}
		if strings.Contains(text, "fnEmailCheck") {
			t.Fatalf("%s must not call fnEmailCheck", name)
		}
	}
}
