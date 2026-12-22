package repo

import (
	"sort"
	"strconv"
	"strings"
)

// verifiedLabModelIDs is the stand-checked MODELS.Models_ID set for laboratory charts.
// Catalog names are "Лаборатория…"; none of the current models contain "КДЛ".
var verifiedLabModelIDs = map[int64]struct{}{
	92:       {},
	93:       {},
	94:       {},
	95:       {},
	135:      {},
	139:      {},
	142:      {},
	149:      {},
	178:      {},
	199:      {},
	281:      {},
	10000028: {},
}

// labModelNameSQL is the centralized MODELS predicate used by history, years and calendar.
// It is intentionally wider than a single '%КДЛ%' match.
const labModelNameSQL = `(
    ISNULL(md.ModeleName, '') LIKE N'%КДЛ%'
    OR ISNULL(md.ModeleName, '') LIKE N'%лаборат%'
    OR ISNULL(md.ModeleName, '') LIKE N'%Лаборат%'
    OR ISNULL(md.ModeleName, '') LIKE N'%LabConnect%'
  )`

func labModelExcludeSQL() string {
	return `
  AND ISNULL(m.MODELS_ID, 0) NOT IN (` + labModelIDList() + `)
  AND NOT ` + labModelNameSQL
}

func labModelIDList() string {
	ids := make([]int64, 0, len(verifiedLabModelIDs))
	for id := range verifiedLabModelIDs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	if len(parts) == 0 {
		return "0"
	}
	return strings.Join(parts, ",")
}

func isLabChart(modelsID int64, modelName string) bool {
	if modelsID > 0 {
		if _, ok := verifiedLabModelIDs[modelsID]; ok {
			return true
		}
	}
	return labModelName(modelName)
}

func labModelName(modelName string) bool {
	n := strings.ToLower(strings.TrimSpace(modelName))
	if n == "" {
		return false
	}
	return strings.Contains(n, "кдл") ||
		strings.Contains(n, "лаборат") ||
		strings.Contains(n, "labconnect")
}

// chartPublicationSQL is the shared MOTCONSU visibility gate.
// CONS_STATUS is not part of publication.
const chartPublicationSQL = `
  AND UPPER(LTRIM(RTRIM(ISNULL(m.REC_STATUS, '')))) IN ('A', 'W')
  AND (CAST(ISNULL(m.PUBLISHED, 0) AS int) = 1 OR CAST(ISNULL(md.AUTO_PUBLIC, 0) AS int) = 1)`
