package repo

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProfileSelectLabel_Shapes(t *testing.T) {
	cases := []struct {
		nom, prenom, patronyme string
		wantParts              int
		wantEndsDot            bool
		wantEmpty              bool
	}{
		{"иванов", "иван", "иванович", 3, true, false},
		{"иванов", "иван", "", 2, true, false},
		{"петров-сидоров", "пётр", "петрович", 3, true, false},
		{"  иванов  ", "  иван  иванович  ", "иванович", 2, true, false}, // patronymic deduped from prenom
		{"", "", "", 0, false, true},
		{"иванов", "", "", 1, true, false}, // last initial only
	}
	for i, tc := range cases {
		got := ProfileSelectLabel(tc.nom, tc.prenom, tc.patronyme)
		if tc.wantEmpty {
			if got != "" {
				t.Fatalf("case %d: want empty", i)
			}
			continue
		}
		parts := strings.Fields(got)
		if len(parts) != tc.wantParts {
			t.Fatalf("case %d: parts=%d", i, len(parts))
		}
		last := parts[len(parts)-1]
		if tc.wantEndsDot != strings.HasSuffix(last, ".") {
			t.Fatalf("case %d: initial suffix", i)
		}
		if tc.wantEndsDot && utf8.RuneCountInString(last) != 2 {
			t.Fatalf("case %d: initial width", i)
		}
		// Never assert or print the live label string.
	}
}

func TestDisambiguateProfileSelectLabels(t *testing.T) {
	in := []string{"A B C.", "A B C.", "X Y Z.", "A B C."}
	out := DisambiguateProfileSelectLabels(in)
	if len(out) != 4 {
		t.Fatalf("len=%d", len(out))
	}
	if out[0] != in[0] {
		t.Fatalf("first should stay base")
	}
	if !strings.HasSuffix(out[1], " · 2") || !strings.HasSuffix(out[3], " · 3") {
		t.Fatalf("collision suffixes")
	}
	if strings.Contains(out[2], " · ") {
		t.Fatalf("unique label must not get suffix")
	}
}
