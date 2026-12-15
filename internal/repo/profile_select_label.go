package repo

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProfileSelectLabel builds the OTP profile-picker label «Имя Отчество Ф.».
// Without a patronymic: «Имя Ф.». Without a given name: empty (caller falls back).
// Labels are for the post-OTP select UI only — never log or return outside that DTO.
func ProfileSelectLabel(lastName, firstName, middleName string) string {
	first := titleWords(collapseSpaces(firstName))
	middle := titleWords(collapseSpaces(middleName))
	last := collapseSpaces(lastName)

	// If the given name already ends with the separate patronymic, keep exactly one
	// patronymic in the label (strip the duplicate from the name, keep middle).
	if middle != "" && prenomEndsWithPatronym(first, middle) {
		first = stripTrailingPatronym(first, middle)
	}
	initial := lastInitial(last)

	parts := make([]string, 0, 3)
	if first != "" {
		parts = append(parts, first)
	}
	if middle != "" {
		parts = append(parts, middle)
	}
	if initial != "" {
		parts = append(parts, initial)
	}
	return strings.Join(parts, " ")
}

// DisambiguateProfileSelectLabels appends « · 2», « · 3», … to colliding labels
// within one confirmed address group (stable order preserved).
func DisambiguateProfileSelectLabels(labels []string) []string {
	if len(labels) == 0 {
		return labels
	}
	out := make([]string, len(labels))
	copy(out, labels)
	counts := map[string]int{}
	seen := map[string]int{}
	for _, l := range out {
		counts[l]++
	}
	for i, l := range out {
		if counts[l] < 2 {
			continue
		}
		seen[l]++
		n := seen[l]
		if n == 1 {
			continue
		}
		out[i] = l + " · " + strconv.Itoa(n)
	}
	// First occurrence keeps the base label; subsequent get « · 2», « · 3», …
	return out
}

func stripTrailingPatronym(first, middle string) string {
	fields := strings.Fields(first)
	midFields := strings.Fields(middle)
	if len(fields) == 0 || len(midFields) == 0 {
		return first
	}
	if len(fields) < len(midFields) {
		return first
	}
	suffix := fields[len(fields)-len(midFields):]
	for i := range midFields {
		if foldYo(strings.ToLower(suffix[i])) != foldYo(strings.ToLower(midFields[i])) {
			return first
		}
	}
	return strings.Join(fields[:len(fields)-len(midFields)], " ")
}

func lastInitial(last string) string {
	if last == "" {
		return ""
	}
	tok := strings.Fields(last)[0]
	r, _ := utf8.DecodeRuneInString(tok)
	if r == utf8.RuneError {
		return ""
	}
	return string(unicode.ToUpper(r)) + "."
}

func titleWords(s string) string {
	if s == "" {
		return ""
	}
	fields := strings.Fields(s)
	for i, w := range fields {
		fields[i] = titleWord(w)
	}
	return strings.Join(fields, " ")
}

func titleWord(w string) string {
	r, size := utf8.DecodeRuneInString(w)
	if r == utf8.RuneError {
		return w
	}
	rest := w[size:]
	var b strings.Builder
	b.WriteRune(unicode.ToUpper(r))
	for _, rr := range rest {
		b.WriteRune(unicode.ToLower(rr))
	}
	return b.String()
}
