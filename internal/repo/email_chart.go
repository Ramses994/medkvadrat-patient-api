package repo

import "strings"

// ChartEmail is the mailbox used for the cabinet.
// The chart stores it in ELEKTRONNAYA_POCHTA; PATIENTS.EMAIL is the legacy column and is usually empty.
// The check follows the same shape as dbo.fnEmailCheck without calling that function.
func ChartEmail(pochta, legacy string) string {
	if ok, value := checkedChartEmail(pochta); ok {
		return value
	}
	if ok, value := checkedChartEmail(legacy); ok {
		return value
	}
	return ""
}

func checkedChartEmail(raw string) (bool, string) {
	value := strings.TrimSpace(raw)
	if len(value) < 6 || len(value) > 254 {
		return false, ""
	}
	if strings.ContainsAny(value, " \t\r\n") {
		return false, ""
	}
	at := strings.IndexByte(value, '@')
	if at <= 0 || strings.Count(value, "@") != 1 {
		return false, ""
	}
	domain := value[at+1:]
	dot := strings.LastIndexByte(domain, '.')
	if dot <= 0 || dot >= len(domain)-1 {
		return false, ""
	}
	return true, value
}
