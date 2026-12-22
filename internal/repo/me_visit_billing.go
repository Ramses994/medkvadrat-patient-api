package repo

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// VisitService is one billed line for a visit (patient-safe labels and payment flags).
type VisitService struct {
	BillDetID     int64
	BillID        int64
	Name          string
	Quantity      float64
	TotalPrice    *float64 // nil preserves SQL NULL through JSON
	PriceToPay    *float64 // nil preserves SQL NULL through JSON
	PaymentStatus string   // paid | unpaid | free | cancelled | unknown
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
	ResultText  string
}

type servicePayFlags struct {
	Cancel     bool
	AutoCancel bool
	PayCancel  bool // FM_BILLDET_PAY.CANCEL / IS_STORNO with no live full pay
	IsPayFull  bool
	FreePay    bool
	Total      sql.NullFloat64
	ToPay      sql.NullFloat64
	PaidAmount float64 // net TRAN_AMOUNT - UNDO_AMOUNT across live payment rows
}

const payAmountEpsilon = 0.005

// classifyServicePayment maps Medialog bill-line flags and amounts to a cabinet payment status.
// NULL totals/dues are not treated as zero: they stay unknown unless another signal is definitive.
func classifyServicePayment(f servicePayFlags) (status string, isPaid bool, label string) {
	if f.Cancel || f.AutoCancel || f.PayCancel {
		return "cancelled", false, "Отменена"
	}
	// Missing TOTAL_PRICE with a positive due cannot be free/paid even if FREE_PAY / IS_PAY_FULL are set.
	if !f.Total.Valid && f.ToPay.Valid && f.ToPay.Float64 > 0 {
		return "unknown", false, "Статус оплаты неизвестен"
	}
	if f.FreePay {
		return "free", false, "Без оплаты"
	}
	if f.IsPayFull {
		return "paid", true, "Оплачено"
	}

	paidByAmount := f.Total.Valid && f.Total.Float64 > 0 && f.PaidAmount+payAmountEpsilon >= f.Total.Float64
	if paidByAmount {
		return "paid", true, "Оплачено"
	}
	// Partial net payment must win over a zero PRICE_TO_PAY before that branch marks paid.
	partialPay := f.Total.Valid && f.Total.Float64 > 0 &&
		f.PaidAmount > payAmountEpsilon &&
		f.PaidAmount+payAmountEpsilon < f.Total.Float64
	if partialPay {
		return "unpaid", false, "Не оплачено"
	}
	if f.ToPay.Valid && f.ToPay.Float64 == 0 && f.Total.Valid && f.Total.Float64 > 0 {
		return "paid", true, "Оплачено"
	}
	if f.Total.Valid && f.Total.Float64 == 0 && f.ToPay.Valid && f.ToPay.Float64 == 0 {
		return "free", false, "Без оплаты"
	}
	if f.ToPay.Valid && f.ToPay.Float64 > 0 {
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

// logVisitExtra records a fixed-class extras failure without raw error text.
var logVisitExtra = func(class string, patientID, planningID int64) {
	slog.Error("visit extras unavailable", "class", class, "patient_id", patientID, "planning_id", planningID)
}

// loadVisitServices is replaced in unit tests so existing visit mocks stay closed.
var loadVisitServices = loadVisitServicesDB

func loadVisitServicesDB(ctx context.Context, db *sql.DB, patientID, planningID, motID int64, visitDay sql.NullTime, dayUnique bool) ([]VisitService, error) {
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
  d.TOTAL_PRICE,
  d.PRICE_TO_PAY,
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
    SELECT SUM(COALESCE(pay.TRAN_AMOUNT, 0) - COALESCE(pay.UNDO_AMOUNT, 0))
    FROM FM_BILLDET_PAY bp
    INNER JOIN FM_PAYMENTS pay ON pay.FM_BILLDET_PAY_ID = bp.FM_BILLDET_PAY_ID
    WHERE bp.FM_BILLDET_ID = d.FM_BILLDET_ID
      AND ISNULL(bp.CANCEL, 0) = 0
      AND ISNULL(bp.IS_STORNO, 0) = 0
      AND pay.FM_PAYMENTS_ID IS NOT NULL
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
      @day_unique = 1
      AND @has_day = 1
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
		sql.Named("day_unique", boolToBit(dayUnique)),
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
			detID, billID                                int64
			name                                         string
			qty                                          float64
			total, toPay                                 sql.NullFloat64
			cancel, autoCancel, freePay, payFull, payBad bitInt
			paidAmount                                   float64
		)
		if err := rows.Scan(
			&detID, &billID, &name, &qty, &total, &toPay,
			&cancel, &autoCancel, &freePay, &payFull, &paidAmount, &payBad,
		); err != nil {
			return nil, fmt.Errorf("visit services: %w", err)
		}
		name = strings.TrimSpace(name)
		if detID <= 0 || name == "" {
			continue
		}
		if paidAmount < 0 {
			paidAmount = 0
		}
		status, isPaid, label := classifyServicePayment(servicePayFlags{
			Cancel:     cancel == 1,
			AutoCancel: autoCancel == 1,
			PayCancel:  payBad == 1 && payFull == 0 && paidAmount <= payAmountEpsilon,
			IsPayFull:  payFull == 1,
			FreePay:    freePay == 1,
			Total:      total,
			ToPay:      toPay,
			PaidAmount: paidAmount,
		})
		item := VisitService{
			BillDetID:     detID,
			BillID:        billID,
			Name:          name,
			Quantity:      qty,
			PaymentStatus: status,
			IsPaid:        isPaid,
			PaymentLabel:  label,
		}
		if total.Valid {
			v := total.Float64
			item.TotalPrice = &v
		}
		if toPay.Valid {
			v := toPay.Float64
			item.PriceToPay = &v
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit services: %w", err)
	}
	return out, nil
}

// loadVisitReferrals is replaced in unit tests so existing visit mocks stay closed.
var loadVisitReferrals = loadVisitReferralsDB

func loadVisitReferralsDB(ctx context.Context, db *sql.DB, patientID, planningID, motID int64, visitDay sql.NullTime, dayUnique bool) ([]VisitReferral, error) {
	rows, err := db.QueryContext(ctx, `
SELECT TOP 100
  p.PATDIREC_ID,
  COALESCE(
    NULLIF(LTRIM(RTRIM(CAST(p.DESCRIPTION AS nvarchar(500)))), ''),
    NULLIF(LTRIM(RTRIM(CAST(p.LAB_DESCRIPTION AS nvarchar(500)))), ''),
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
      @day_unique = 1
      AND @has_day = 1
      AND (p.PLANNING_ID IS NULL OR p.PLANNING_ID = 0)
      AND (p.PLANNING_CR_ID IS NULL OR p.PLANNING_CR_ID = 0)
      AND (p.MOTCONSU_ID IS NULL OR p.MOTCONSU_ID = 0)
      AND COALESCE(p.CREATE_DATE_TIME, p.KRN_CREATE_DATE) IS NOT NULL
      AND CAST(COALESCE(p.CREATE_DATE_TIME, p.KRN_CREATE_DATE) AS date) = @visit_day
    )
  )
ORDER BY p.PATDIREC_ID DESC`,
		sql.Named("pid", patientID),
		sql.Named("planning", planningID),
		sql.Named("mot", motID),
		sql.Named("day_unique", boolToBit(dayUnique)),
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
	return attachReferralConclusions(ctx, db, patientID, out)
}

// planningDayUnique is replaced in unit tests so existing visit mocks stay closed.
var planningDayUnique = planningVisitDayUniqueDB

func planningVisitDayUniqueDB(ctx context.Context, db *sql.DB, patientID, planningID int64, visitDay sql.NullTime) (bool, error) {
	if !visitDay.Valid || patientID <= 0 || planningID <= 0 {
		return false, nil
	}
	var n int
	err := db.QueryRowContext(ctx, `
SELECT COUNT_BIG(*)
FROM PLANNING p
WHERE p.PATIENTS_ID = @pid
  AND ISNULL(p.STATUS, 0) = 0
  AND `+visitCalendarDayExpr+` IS NOT NULL
  AND `+visitCalendarDayExpr+` = @visit_day`,
		sql.Named("pid", patientID),
		sql.Named("visit_day", nullDate(visitDay)),
	).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("visit day unique: %w", err)
	}
	return n == 1, nil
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

func nf(v float64) sql.NullFloat64 {
	return sql.NullFloat64{Float64: v, Valid: true}
}
