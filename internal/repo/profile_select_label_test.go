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
		// Name already contains patronymic + separate field: keep one patronymic → 3 parts.
		{"  иванов  ", "  иван  иванович  ", "иванович", 3, true, false},
		// Compound patronymic duplicated at end of given name → strip 2-word suffix → 4 parts (not 6).
		{"иванов", "мария алиевна кызы", "алиевна кызы", 4, true, false},
		{"", "", "", 0, false, true},
		{"иванов", "", "", 1, true, false},
		{"сидоров", "пётр", "петрович", 3, true, false},
		{"ковалёв", "алексей", "алексеевич", 3, true, false},
		{"иванов", "мария", "алиевна кызы", 4, true, false},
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
		// Case / yo: first letter of given name must be uppercase when present.
		if tc.prenom != "" && len(parts) >= 2 {
			r, _ := utf8.DecodeRuneInString(parts[0])
			if r != unicodeToUpper(r) {
				t.Fatalf("case %d: given name case", i)
			}
		}
		// Never assert or print the live label string.
	}
}

func unicodeToUpper(r rune) rune {
	if r >= 'а' && r <= 'я' {
		return r - ('а' - 'А')
	}
	if r == 'ё' {
		return 'Ё'
	}
	if r >= 'a' && r <= 'z' {
		return r - ('a' - 'A')
	}
	return r
}

func TestProfileSelectLabel_YoAndCompoundPatronym(t *testing.T) {
	got := ProfileSelectLabel("иванов", "пётр", "петрович")
	parts := strings.Fields(got)
	if len(parts) != 3 {
		t.Fatalf("yo parts=%d", len(parts))
	}
	// First word should start with Cyrillic capital Pe (П), not soft pe.
	r, _ := utf8.DecodeRuneInString(parts[0])
	if r != 'П' {
		t.Fatalf("yo title case")
	}
	got2 := ProfileSelectLabel("иванов", "мария", "алиевна кызы")
	if len(strings.Fields(got2)) != 4 {
		t.Fatalf("compound patronym parts")
	}
	got3 := ProfileSelectLabel("иванов", "мария алиевна кызы", "алиевна кызы")
	if len(strings.Fields(got3)) != 4 {
		t.Fatalf("compound duplicate strip parts")
	}
	got4 := ProfileSelectLabel("иванов", "", "петрович")
	if len(strings.Fields(got4)) != 2 {
		t.Fatalf("empty given name with patronymic parts")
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
