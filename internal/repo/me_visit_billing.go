package repo

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// VisitService is one billed line for a visit (patient-safe labels and payment flags).
type VisitService struct {
	BillDetID     int64
	BillID        int64
	Name          string
	Quantity      float64
	TotalPrice    float64
	PriceToPay    float64
	PaymentStatus string // paid | unpaid | free | cancelled | unknown
	IsPaid        bool
	PaymentLabel  string
}

// VisitReferral is one PATDIREC direction linked to the visit (visible text only).
type VisitReferral struct {
	PatdirecID  int64
	Text        string
	StatusLabel string
	CreatedAt   string
	ReadyAt     string
}

type servicePayFlags struct {
	Cancel     bool
	AutoCancel bool
	PayCancel  bool // FM_BILLDET_PAY.CANCEL or IS_STORNO without a live payment
	IsPayFull  bool
	HasPayment bool
	TotalPrice float64
	PriceToPay float64
	FreePay    bool
}

// classifyServicePayment maps Medialog bill-line flags to a cabinet payment status.
func classifyServicePayment(f servicePayFlags) (status string, isPaid bool, label string) {
	if f.Cancel || f.AutoCancel || f.PayCancel {
		return "cancelled", false, "Отменена"
	}
	if f.FreePay {
		return "free", false, "Без оплаты"
	}
	if f.IsPayFull || f.HasPayment || (f.PriceToPay == 0 && f.TotalPrice > 0) {
		return "paid", true, "Оплачено"
	}
	if f.TotalPrice == 0 && f.PriceToPay == 0 {
		return "free", false, "Без оплаты"
	}
	if f.PriceToPay > 0 {
		return "unpaid", false, "Не оплачено"
	}
	return "unknown", false, "Статус оплаты неизвестен"
}

func referralStatusLabel(cancelled bool, dirState int) string {
	if cancelled || dirState == 3 {
		return "Отменено"
	}
	switch dirState {
	case 0:
		return "Создано"
	case 1:
		return "В работе"
	case 2:
		return "Готово"
	default:
		return "Направление"
	}
}

func visitDayFromStartsAt(startsAt string) sql.NullTime {
	startsAt = strings.TrimSpace(startsAt)
	if startsAt == "" {
		return sql.NullTime{}
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, startsAt, time.Local); err == nil {
			day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
			return sql.NullTime{Valid: true, Time: day}
		}
	}
	return sql.NullTime{}
}

// loadVisitServices is replaced in unit tests so existing visit mocks stay closed.
var loadVisitServices = loadVisitServicesDB

func loadVisitServicesDB(ctx context.Context, db *sql.DB, patientID, planningID, motID int64, visitDay sql.NullTime) ([]VisitService, error) {
	rows, err := db.QueryContext(ctx, `
SELECT TOP 200
  d.FM_BILLDET_ID,
  b.FM_BILL_ID,
  COALESCE(
    NULLIF(LTRIM(RTRIM(s.WEB_NAME)), ''),
    NULLIF(LTRIM(RTRIM(s.LABEL)), ''),
    NULLIF(LTRIM(RTRIM(CAST(s.DESCRIPTION AS nvarchar(500)))), ''),
    ''
  ),
  ISNULL(d.CNT, 0),
  ISNULL(d.TOTAL_PRICE, 0),
  ISNULL(d.PRICE_TO_PAY, 0),
  CAST(ISNULL(d.CANCEL, 0) AS int),
  CAST(ISNULL(d.AUTO_CANCELLED, 0) AS int),
  CAST(ISNULL(d.FREE_PAY, 0) AS int),
  ISNULL((
    SELECT MAX(CAST(ISNULL(bp.IS_PAY_FULL, 0) AS int))
    FROM FM_BILLDET_PAY bp
    WHERE bp.FM_BILLDET_ID = d.FM_BILLDET_ID
      AND ISNULL(bp.CANCEL, 0) = 0
      AND ISNULL(bp.IS_STORNO, 0) = 0
  ), 0),
  ISNULL((
    SELECT TOP 1 1
    FROM FM_BILLDET_PAY bp
    INNER JOIN FM_PAYMENTS pay ON pay.FM_BILLDET_PAY_ID = bp.FM_BILLDET_PAY_ID
    WHERE bp.FM_BILLDET_ID = d.FM_BILLDET_ID
      AND ISNULL(bp.CANCEL, 0) = 0
      AND ISNULL(bp.IS_STORNO, 0) = 0
      AND pay.FM_PAYMENTS_ID IS NOT NULL
      AND COALESCE(pay.UNDO_AMOUNT, 0) = 0
  ), 0),
  ISNULL((
    SELECT MAX(CASE
      WHEN ISNULL(bp.CANCEL, 0) = 1 OR ISNULL(bp.IS_STORNO, 0) = 1 THEN 1
      ELSE 0
    END)
    FROM FM_BILLDET_PAY bp
    WHERE bp.FM_BILLDET_ID = d.FM_BILLDET_ID
  ), 0)
FROM FM_BILLDET d
INNER JOIN FM_BILL b ON b.FM_BILL_ID = d.FM_BILL_ID
LEFT JOIN FM_SERV s ON s.FM_SERV_ID = d.FM_SERV_ID
WHERE b.PATIENTS_ID = @pid
  AND (
    b.PLANNING_ID = @planning
    OR (@mot > 0 AND b.MOTCONSU_ID = @mot)
    OR (
      @has_day = 1
      AND (b.PLANNING_ID IS NULL OR b.PLANNING_ID = 0)
      AND (b.MOTCONSU_ID IS NULL OR b.MOTCONSU_ID = 0)
      AND b.BILL_DATE IS NOT NULL
      AND CAST(b.BILL_DATE AS date) = @visit_day
    )
  )
ORDER BY d.FM_BILLDET_ID`,
		sql.Named("pid", patientID),
		sql.Named("planning", planningID),
		sql.Named("mot", motID),
		sql.Named("has_day", boolToBit(visitDay.Valid)),
		sql.Named("visit_day", nullDate(visitDay)),
	)
	if err != nil {
		return nil, fmt.Errorf("visit services: %w", err)
	}
	defer rows.Close()

	out := make([]VisitService, 0)
	for rows.Next() {
		var (
			detID, billID                                              int64
			name                                                       string
			qty, total, toPay                                          float64
			cancel, autoCancel, freePay, payFull, hasPay, payCancelBit bitInt
		)
		if err := rows.Scan(
			&detID, &billID, &name, &qty, &total, &toPay,
			&cancel, &autoCancel, &freePay, &payFull, &hasPay, &payCancelBit,
		); err != nil {
			return nil, fmt.Errorf("visit services: %w", err)
		}
		name = strings.TrimSpace(name)
		if detID <= 0 || name == "" {
			continue
		}
		status, isPaid, label := classifyServicePayment(servicePayFlags{
			Cancel:     cancel == 1,
			AutoCancel: autoCancel == 1,
			PayCancel:  payCancelBit == 1 && payFull == 0 && hasPay == 0,
			IsPayFull:  payFull == 1,
			HasPayment: hasPay == 1,
			TotalPrice: total,
			PriceToPay: toPay,
			FreePay:    freePay == 1,
		})
		out = append(out, VisitService{
			BillDetID:     detID,
			BillID:        billID,
			Name:          name,
			Quantity:      qty,
			TotalPrice:    total,
			PriceToPay:    toPay,
			PaymentStatus: status,
			IsPaid:        isPaid,
			PaymentLabel:  label,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit services: %w", err)
	}
	return out, nil
}

// loadVisitReferrals is replaced in unit tests so existing visit mocks stay closed.
var loadVisitReferrals = loadVisitReferralsDB

func loadVisitReferralsDB(ctx context.Context, db *sql.DB, patientID, planningID, motID int64, visitDay sql.NullTime) ([]VisitReferral, error) {
	rows, err := db.QueryContext(ctx, `
SELECT TOP 100
  p.PATDIREC_ID,
  COALESCE(
    NULLIF(LTRIM(RTRIM(CAST(p.DESCRIPTION AS nvarchar(500)))), ''),
    NULLIF(LTRIM(RTRIM(CAST(p.LAB_DESCRIPTION AS nvarchar(500)))), ''),
    NULLIF(LTRIM(RTRIM(CAST(p.COMMENTAIRE AS nvarchar(500)))), ''),
    ''
  ),
  CAST(ISNULL(p.CANCELLED, 0) AS int),
  CAST(ISNULL(p.DIR_STATE, 0) AS int),
  CONVERT(varchar(19), COALESCE(p.CREATE_DATE_TIME, p.KRN_CREATE_DATE), 120),
  CONVERT(varchar(19), p.READY_DATE, 120)
FROM PATDIREC p
WHERE p.PATIENTS_ID = @pid
  AND (
    p.PLANNING_ID = @planning
    OR p.PLANNING_CR_ID = @planning
    OR (@mot > 0 AND p.MOTCONSU_ID = @mot)
    OR (
      @has_day = 1
      AND (p.PLANNING_ID IS NULL OR p.PLANNING_ID = 0)
      AND (p.MOTCONSU_ID IS NULL OR p.MOTCONSU_ID = 0)
      AND COALESCE(p.CREATE_DATE_TIME, p.KRN_CREATE_DATE) IS NOT NULL
      AND CAST(COALESCE(p.CREATE_DATE_TIME, p.KRN_CREATE_DATE) AS date) = @visit_day
    )
  )
ORDER BY p.PATDIREC_ID DESC`,
		sql.Named("pid", patientID),
		sql.Named("planning", planningID),
		sql.Named("mot", motID),
		sql.Named("has_day", boolToBit(visitDay.Valid)),
		sql.Named("visit_day", nullDate(visitDay)),
	)
	if err != nil {
		return nil, fmt.Errorf("visit referrals: %w", err)
	}
	defer rows.Close()

	out := make([]VisitReferral, 0)
	for rows.Next() {
		var (
			id             int64
			text           string
			cancelled      bitInt
			dirState       int
			created, ready sql.NullString
		)
		if err := rows.Scan(&id, &text, &cancelled, &dirState, &created, &ready); err != nil {
			return nil, fmt.Errorf("visit referrals: %w", err)
		}
		text = strings.TrimSpace(text)
		if id <= 0 || text == "" {
			continue
		}
		item := VisitReferral{
			PatdirecID:  id,
			Text:        text,
			StatusLabel: referralStatusLabel(cancelled == 1, dirState),
		}
		if created.Valid {
			item.CreatedAt = strings.TrimSpace(created.String)
		}
		if ready.Valid {
			item.ReadyAt = strings.TrimSpace(ready.String)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit referrals: %w", err)
	}
	return out, nil
}

func boolToBit(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nullDate(v sql.NullTime) any {
	if !v.Valid {
		return nil
	}
	return v.Time.Format("2006-01-02")
}
