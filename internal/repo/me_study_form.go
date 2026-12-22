package repo

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// chartStudyForms is the patient-owned instrumental text for one MOTCONSU.
// DATA209 has no SOURCE_MOTCONSU_ID: a filled ZAKLYHENIE is kept even when the
// direction link is absent. DIR_ANSW has no PATIENTS_ID, so every hop is
// re-checked against PATDIREC, MOTCONSU and DATA209.
type chartStudyForms struct {
	Kind       string
	Method     string
	Organ      string
	Protocol   string
	Conclusion string
	Note       string
}

var loadChartStudyForms = loadChartStudyFormsDB

func loadChartStudyFormsDB(ctx context.Context, db *sql.DB, patientID, motID int64) (chartStudyForms, error) {
	var out chartStudyForms
	if patientID <= 0 || motID <= 0 || db == nil {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT
  CAST(d.VID_ISSLEDOVANIQ AS nvarchar(max)),
  CAST(d.STOMATOLOGIHESKOE_ISSLEDO AS nvarchar(max))
FROM DATA198 d
INNER JOIN MOTCONSU m ON m.MOTCONSU_ID = d.MOTCONSU_ID AND m.PATIENTS_ID = d.PATIENTS_ID
WHERE d.MOTCONSU_ID = @mid
  AND d.PATIENTS_ID = @pid
  AND m.PATIENTS_ID = @pid
ORDER BY d.DATA198_ID`,
		sql.Named("mid", motID),
		sql.Named("pid", patientID),
	)
	if err != nil {
		return out, fmt.Errorf("visit data198: %w", err)
	}
	defer rows.Close()
	var kinds, dental []string
	for rows.Next() {
		var kind, exam textValue
		if err := rows.Scan(&kind, &exam); err != nil {
			return out, fmt.Errorf("visit data198: %w", err)
		}
		kinds = append(kinds, trimText(kind))
		dental = append(dental, trimText(exam))
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("visit data198: %w", err)
	}
	out.Kind = joinNonEmpty(append(kinds, dental...))

	formRows, err := db.QueryContext(ctx, `
SELECT
  CAST(d.METOD_ISSLEDOVANIQ AS nvarchar(max)),
  CAST(d.ORGAN AS nvarchar(max)),
  CAST(d.PROTOKOL_ISSLEDOVANIQ AS nvarchar(max)),
  CAST(d.ZAKLYHENIE AS nvarchar(max)),
  CAST(d.PRIMEHANIE AS nvarchar(max))
FROM DATA209 d
INNER JOIN MOTCONSU m ON m.MOTCONSU_ID = d.MOTCONSU_ID AND m.PATIENTS_ID = d.PATIENTS_ID
WHERE d.MOTCONSU_ID = @mid
  AND d.PATIENTS_ID = @pid
  AND m.PATIENTS_ID = @pid
ORDER BY d.DATA209_ID`,
		sql.Named("mid", motID),
		sql.Named("pid", patientID),
	)
	if err != nil {
		return out, fmt.Errorf("visit data209: %w", err)
	}
	defer formRows.Close()
	var methods, organs, protocols, conclusions, notes []string
	seen := map[string]struct{}{}
	for formRows.Next() {
		var method, organ, protocol, conclusion, note textValue
		if err := formRows.Scan(&method, &organ, &protocol, &conclusion, &note); err != nil {
			return out, fmt.Errorf("visit data209: %w", err)
		}
		key := strings.Join([]string{trimText(method), trimText(organ), trimText(protocol), trimText(conclusion), trimText(note)}, "\x1e")
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		methods = append(methods, trimText(method))
		organs = append(organs, trimText(organ))
		protocols = append(protocols, trimText(protocol))
		conclusions = append(conclusions, trimText(conclusion))
		notes = append(notes, trimText(note))
	}
	if err := formRows.Err(); err != nil {
		return out, fmt.Errorf("visit data209: %w", err)
	}
	out.Method = joinNonEmpty(methods)
	out.Organ = joinNonEmpty(organs)
	out.Protocol = joinNonEmpty(protocols)
	out.Conclusion = joinNonEmpty(conclusions)
	out.Note = joinNonEmpty(notes)
	return out, nil
}

func appendChartStudySections(sections []VisitSection, forms chartStudyForms) []VisitSection {
	add := func(key, title, text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		sections = append(sections, VisitSection{Key: key, Title: title, Text: text})
	}
	add("study_kind", "Вид исследования", forms.Kind)
	add("study_method", "Метод исследования", forms.Method)
	add("study_organ", "Область исследования", forms.Organ)
	add("study_protocol", "Протокол исследования", forms.Protocol)
	add("study_conclusion", "Заключение", forms.Conclusion)
	add("study_note", "Примечание", forms.Note)
	return sections
}

// referralConclusionSQL follows PATDIREC -> DIR_ANSW.MOTCONSU_RESP_ID -> DATA209.
// SOURCE_MOTCONSU_ID is not used: the column is absent, and a filled conclusion
// must survive an empty source link. Duplicate DIR_ANSW rows collapse on DATA209_ID.
const referralConclusionSQL = `
SELECT DISTINCT
  p.PATDIREC_ID,
  d.DATA209_ID,
  CAST(d.ZAKLYHENIE AS nvarchar(max))
FROM PATDIREC p
INNER JOIN DIR_ANSW a ON a.PATDIREC_ID = p.PATDIREC_ID
INNER JOIN MOTCONSU m ON m.MOTCONSU_ID = a.MOTCONSU_RESP_ID AND m.PATIENTS_ID = p.PATIENTS_ID
INNER JOIN DATA209 d ON d.MOTCONSU_ID = m.MOTCONSU_ID AND d.PATIENTS_ID = p.PATIENTS_ID
LEFT JOIN MODELS md ON md.Models_ID = m.MODELS_ID
WHERE p.PATIENTS_ID = @pid
  AND a.MOTCONSU_RESP_ID IS NOT NULL
  AND a.MOTCONSU_RESP_ID > 0
  AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')
` + chartPublicationSQL + `
  AND NULLIF(LTRIM(RTRIM(CAST(d.ZAKLYHENIE AS nvarchar(max)))), '') IS NOT NULL
ORDER BY p.PATDIREC_ID, d.DATA209_ID`

func attachReferralConclusions(ctx context.Context, db *sql.DB, patientID int64, referrals []VisitReferral) ([]VisitReferral, error) {
	if patientID <= 0 || len(referrals) == 0 || db == nil {
		return referrals, nil
	}
	rows, err := db.QueryContext(ctx, referralConclusionSQL, sql.Named("pid", patientID))
	if err != nil {
		return nil, fmt.Errorf("visit referral conclusion: %w", err)
	}
	defer rows.Close()
	byDir := map[int64][]string{}
	seen := map[int64]map[int64]struct{}{}
	for rows.Next() {
		var dirID, formID int64
		var conclusion textValue
		if err := rows.Scan(&dirID, &formID, &conclusion); err != nil {
			return nil, fmt.Errorf("visit referral conclusion: %w", err)
		}
		text := trimText(conclusion)
		if dirID <= 0 || formID <= 0 || text == "" {
			continue
		}
		if seen[dirID] == nil {
			seen[dirID] = map[int64]struct{}{}
		}
		if _, dup := seen[dirID][formID]; dup {
			continue
		}
		seen[dirID][formID] = struct{}{}
		byDir[dirID] = append(byDir[dirID], text)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit referral conclusion: %w", err)
	}
	for i := range referrals {
		if parts := byDir[referrals[i].PatdirecID]; len(parts) > 0 {
			referrals[i].ResultText = joinNonEmpty(parts)
		}
	}
	return referrals, nil
}
