package repo

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func init() {
	loadChartStudyForms = func(context.Context, *sql.DB, int64, int64) (chartStudyForms, error) {
		return chartStudyForms{}, nil
	}
}

func TestClassifyServicePayment(t *testing.T) {
	cases := []struct {
		name   string
		flags  servicePayFlags
		status string
		paid   bool
	}{
		{"cancelled_det", servicePayFlags{Cancel: true, Total: nf(100), ToPay: nf(100)}, "cancelled", false},
		{"auto_cancelled", servicePayFlags{AutoCancel: true}, "cancelled", false},
		{"pay_cancel", servicePayFlags{PayCancel: true, ToPay: nf(50)}, "cancelled", false},
		{"is_pay_full", servicePayFlags{IsPayFull: true, Total: nf(100), ToPay: nf(0)}, "paid", true},
		{"paid_by_amount", servicePayFlags{Total: nf(100), ToPay: nf(100), PaidAmount: 100}, "paid", true},
		{"partial_pay", servicePayFlags{Total: nf(100), ToPay: nf(40), PaidAmount: 60}, "unpaid", false},
		{"partial_zero_due", servicePayFlags{Total: nf(100), ToPay: nf(0), PaidAmount: 40}, "unpaid", false},
		{"any_payment_not_enough", servicePayFlags{Total: nf(100), ToPay: nf(100), PaidAmount: 10}, "unpaid", false},
		{"zero_due_with_total", servicePayFlags{Total: nf(1500), ToPay: nf(0)}, "paid", true},
		{"free_zero", servicePayFlags{Total: nf(0), ToPay: nf(0)}, "free", false},
		{"free_flag", servicePayFlags{FreePay: true, Total: nf(10), ToPay: nf(10)}, "free", false},
		{"unpaid", servicePayFlags{Total: nf(2000), ToPay: nf(2000)}, "unpaid", false},
		{"null_amounts", servicePayFlags{}, "unknown", false},
		{"null_total_zero_due", servicePayFlags{ToPay: nf(0)}, "unknown", false},
		{"null_total_with_due", servicePayFlags{ToPay: nf(50), PaidAmount: 10}, "unknown", false},
		{"null_total_due_with_is_pay_full", servicePayFlags{IsPayFull: true, ToPay: nf(50)}, "unknown", false},
		{"null_total_due_with_free_pay", servicePayFlags{FreePay: true, ToPay: nf(50)}, "unknown", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, paid, label := classifyServicePayment(tc.flags)
			if status != tc.status || paid != tc.paid || label == "" {
				t.Fatalf("status=%s paid=%v label=%q", status, paid, label)
			}
		})
	}
}

func TestReferralStatusLabel(t *testing.T) {
	if referralStatusLabel(true, 0) != "Отменено" {
		t.Fatal("cancelled")
	}
	if referralStatusLabel(false, 3) != "Отменено" {
		t.Fatal("dir_state 3")
	}
	if referralStatusLabel(false, 2) != "Готово" {
		t.Fatal("ready")
	}
}

func TestLoadVisitServicesDB_PaymentVariants(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{
		"DET", "BILL", "NAME", "CNT", "TOTAL", "TOPAY", "CANCEL", "AUTO", "FREE", "PAYFULL", "PAIDAMT", "PAYBAD",
	}
	mock.ExpectQuery(`(?s)FROM FM_BILLDET d[\s\S]*FM_BILL b[\s\S]*@day_unique`).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(int64(1), int64(10), "Криодеструкция бородавки", 1.0, 2500.0, 0.0, int64(0), int64(0), int64(0), int64(1), 0.0, int64(0)).
		AddRow(int64(2), int64(10), "Консультация", 1.0, 1500.0, 1500.0, int64(0), int64(0), int64(0), int64(0), 0.0, int64(0)).
		AddRow(int64(3), int64(11), "Перевязка", 1.0, 0.0, 0.0, int64(0), int64(0), int64(0), int64(0), 0.0, int64(0)).
		AddRow(int64(4), int64(12), "Отменённая услуга", 1.0, 500.0, 500.0, int64(1), int64(0), int64(0), int64(0), 0.0, int64(0)).
		AddRow(int64(5), int64(13), "Оплата через FM_PAYMENTS", 1.0, 800.0, 800.0, int64(0), int64(0), int64(0), int64(0), 800.0, int64(0)).
		AddRow(int64(6), int64(14), "Частичная оплата", 1.0, 1000.0, 400.0, int64(0), int64(0), int64(0), int64(0), 600.0, int64(0)).
		AddRow(int64(7), int64(15), "Частичная при нулевой доплате", 1.0, 1000.0, 0.0, int64(0), int64(0), int64(0), int64(0), 400.0, int64(0)).
		AddRow(int64(8), int64(16), "Суммы неизвестны", 1.0, nil, nil, int64(0), int64(0), int64(0), int64(0), 0.0, int64(0)).
		AddRow(int64(9), int64(17), "Нет total при due", 1.0, nil, 50.0, int64(0), int64(0), int64(0), int64(0), 10.0, int64(0)))

	got, err := loadVisitServicesDB(context.Background(), db, 7, 55, 0, sql.NullTime{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 {
		t.Fatalf("n=%d", len(got))
	}
	if got[0].PaymentStatus != "paid" || !got[0].IsPaid || got[0].Name != "Криодеструкция бородавки" {
		t.Fatalf("%+v", got[0])
	}
	if got[1].PaymentStatus != "unpaid" || got[1].IsPaid {
		t.Fatalf("%+v", got[1])
	}
	if got[2].PaymentStatus != "free" {
		t.Fatalf("%+v", got[2])
	}
	if got[3].PaymentStatus != "cancelled" {
		t.Fatalf("%+v", got[3])
	}
	if got[4].PaymentStatus != "paid" || !got[4].IsPaid {
		t.Fatalf("%+v", got[4])
	}
	if got[5].PaymentStatus != "unpaid" || got[5].IsPaid {
		t.Fatalf("partial %+v", got[5])
	}
	if got[6].PaymentStatus != "unpaid" || got[6].IsPaid {
		t.Fatalf("partial zero due %+v", got[6])
	}
	if got[7].PaymentStatus != "unknown" || got[7].TotalPrice != nil || got[7].PriceToPay != nil {
		t.Fatalf("null sums %+v", got[7])
	}
	if got[8].PaymentStatus != "unknown" || got[8].TotalPrice != nil || got[8].PriceToPay == nil {
		t.Fatalf("null total with due %+v", got[8])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadVisitReferralsDB_BoundAndDateFallback(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM PATDIREC p[\s\S]*PLANNING_CR_ID[\s\S]*@day_unique`).WillReturnRows(sqlmock.NewRows([]string{
		"ID", "TEXT", "CANCEL", "STATE", "CREATED", "READY",
	}).
		AddRow(int64(100), "ОАК", int64(0), 2, "2026-07-08 10:00:00", "2026-07-09 12:00:00").
		AddRow(int64(101), "Биохимия", int64(0), 0, "2026-06-23 09:00:00", nil).
		AddRow(int64(102), "", int64(0), 0, "2026-06-23 09:00:00", nil))
	mock.ExpectQuery(`(?s)FROM PATDIREC p[\s\S]*MOTCONSU_RESP_ID[\s\S]*DATA209`).
		WillReturnRows(sqlmock.NewRows([]string{"PATDIREC_ID", "DATA209_ID", "ZAKLYHENIE"}))

	got, err := loadVisitReferralsDB(context.Background(), db, 7, 55, 900, sql.NullTime{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("empty text must be skipped: %+v", got)
	}
	if got[0].PatdirecID != 100 || got[0].StatusLabel != "Готово" || got[0].ReadyAt == "" {
		t.Fatalf("%+v", got[0])
	}
	if got[1].Text != "Биохимия" || got[1].StatusLabel != "Создано" {
		t.Fatalf("%+v", got[1])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReferralLoaderSource_OmitsCommentaire(t *testing.T) {
	src, err := os.ReadFile("me_visit_billing.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	start := strings.Index(text, "func loadVisitReferralsDB")
	if start < 0 {
		t.Fatal("loader missing")
	}
	chunk := text[start:]
	if end := strings.Index(chunk, "\nfunc "); end > 0 {
		chunk = chunk[:end]
	}
	if strings.Contains(chunk, "COMMENTAIRE") {
		t.Fatal("COMMENTAIRE must stay out of patient referral text")
	}
	if !strings.Contains(chunk, "PLANNING_CR_ID IS NULL") {
		t.Fatal("date fallback must require empty PLANNING_CR_ID")
	}
}

func TestVisitResult_AttachesServicesAndReferrals(t *testing.T) {
	prevS, prevR, prevD := loadVisitServices, loadVisitReferrals, planningDayUnique
	t.Cleanup(func() {
		loadVisitServices, loadVisitReferrals, planningDayUnique = prevS, prevR, prevD
	})
	loadVisitServices = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime, bool) ([]VisitService, error) {
		return []VisitService{{
			BillDetID: 1, BillID: 2, Name: "Услуга", Quantity: 1,
			PaymentStatus: "paid", IsPaid: true, PaymentLabel: "Оплачено",
		}}, nil
	}
	loadVisitReferrals = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime, bool) ([]VisitReferral, error) {
		return []VisitReferral{{PatdirecID: 9, Text: "ОАК", StatusLabel: "Создано"}}, nil
	}
	planningDayUnique = func(context.Context, *sql.DB, int64, int64, sql.NullTime) (bool, error) {
		return true, nil
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-09-02 11:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "t", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Services) != 1 || !got.Services[0].IsPaid {
		t.Fatalf("services %+v", got.Services)
	}
	if len(got.Referrals) != 1 || got.Referrals[0].PatdirecID != 9 {
		t.Fatalf("referrals %+v", got.Referrals)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResult_ExtrasFailureKeepsProtocol(t *testing.T) {
	prevS, prevR, prevD, prevLog := loadVisitServices, loadVisitReferrals, planningDayUnique, logVisitExtra
	t.Cleanup(func() {
		loadVisitServices, loadVisitReferrals, planningDayUnique, logVisitExtra = prevS, prevR, prevD, prevLog
	})
	var classes []string
	logVisitExtra = func(class string, patientID, planningID int64) {
		classes = append(classes, class)
	}
	loadVisitServices = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime, bool) ([]VisitService, error) {
		return nil, errors.New("services boom")
	}
	loadVisitReferrals = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime, bool) ([]VisitReferral, error) {
		return nil, errors.New("referrals boom")
	}
	planningDayUnique = func(context.Context, *sql.DB, int64, int64, sql.NullTime) (bool, error) {
		return false, nil
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-09-02 11:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "жалоба", "", "осмотр", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || got.SummaryText == "" {
		t.Fatalf("protocol must survive extras failure: %+v", got)
	}
	if got.Services == nil || got.Referrals == nil || len(got.Services) != 0 || len(got.Referrals) != 0 {
		t.Fatalf("extras must be empty slices: %+v %+v", got.Services, got.Referrals)
	}
	if len(classes) != 2 || classes[0] != "visit_services" || classes[1] != "visit_referrals" {
		t.Fatalf("classes=%v", classes)
	}
}

func TestVisitResult_UnpublishedChartDoesNotBindMotIDToExtras(t *testing.T) {
	prevS, prevR, prevD := loadVisitServices, loadVisitReferrals, planningDayUnique
	t.Cleanup(func() {
		loadVisitServices, loadVisitReferrals, planningDayUnique = prevS, prevR, prevD
	})
	var gotMot int64 = -1
	loadVisitServices = func(_ context.Context, _ *sql.DB, _, _, motID int64, _ sql.NullTime, _ bool) ([]VisitService, error) {
		gotMot = motID
		return []VisitService{}, nil
	}
	loadVisitReferrals = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime, bool) ([]VisitReferral, error) {
		return []VisitReferral{}, nil
	}
	planningDayUnique = func(context.Context, *sql.DB, int64, int64, sql.NullTime) (bool, error) {
		return false, nil
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-09-02 11:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	// Published=0, AutoPublic=0 → chart not visible to patient.
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", int64(0), int64(0), "t", "", "", ""))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol {
		t.Fatal("unpublished chart must not become a protocol")
	}
	if gotMot != 0 {
		t.Fatalf("motID for extras=%d", gotMot)
	}
}

func TestPlanningVisitDayUniqueDB(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	day := sql.NullTime{Valid: true, Time: time.Date(2026, 9, 2, 0, 0, 0, 0, time.Local)}
	mock.ExpectQuery(`(?s)COUNT_BIG\(\*\)[\s\S]*FROM PLANNING p[\s\S]*DATE_CONS`).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	ok, err := planningVisitDayUniqueDB(context.Background(), db, 7, 55, day)
	if err != nil || !ok {
		t.Fatalf("unique=%v err=%v", ok, err)
	}
	mock.ExpectQuery(`(?s)COUNT_BIG\(\*\)[\s\S]*FROM PLANNING p[\s\S]*DATE_CONS`).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(2))
	ok, err = planningVisitDayUniqueDB(context.Background(), db, 7, 55, day)
	if err != nil || ok {
		t.Fatalf("unique=%v err=%v", ok, err)
	}
}

func TestVisitCalendarDayExpr_CountsDateConsWithoutHeure(t *testing.T) {
	if !strings.Contains(visitCalendarDayExpr, "DATE_CONS") {
		t.Fatal("DATE_CONS required for calendar day")
	}
	if strings.Contains(visitCalendarDayExpr, "HEURE") {
		t.Fatal("calendar day must not require HEURE")
	}
}

func TestLoadVisitServicesDB_DateFallbackOffWhenDayNotUnique(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	day := sql.NullTime{Valid: true, Time: time.Date(2026, 9, 2, 0, 0, 0, 0, time.Local)}
	// dayUnique=false: unlinked same-day bills must not attach to the timed visit.
	mock.ExpectQuery(`(?s)FROM FM_BILLDET d[\s\S]*@day_unique`).WillReturnRows(sqlmock.NewRows([]string{
		"DET", "BILL", "NAME", "CNT", "TOTAL", "TOPAY", "CANCEL", "AUTO", "FREE", "PAYFULL", "PAIDAMT", "PAYBAD",
	}).AddRow(int64(1), int64(10), "Привязанная услуга", 1.0, 100.0, 0.0, int64(0), int64(0), int64(0), int64(1), 0.0, int64(0)))
	got, err := loadVisitServicesDB(context.Background(), db, 7, 55, 0, day, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "Привязанная услуга" {
		t.Fatalf("%+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
