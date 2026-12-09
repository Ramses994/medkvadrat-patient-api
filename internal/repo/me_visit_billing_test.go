package repo

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestClassifyServicePayment(t *testing.T) {
	cases := []struct {
		name   string
		flags  servicePayFlags
		status string
		paid   bool
	}{
		{"cancelled_det", servicePayFlags{Cancel: true, TotalPrice: 100, PriceToPay: 100}, "cancelled", false},
		{"auto_cancelled", servicePayFlags{AutoCancel: true}, "cancelled", false},
		{"pay_cancel", servicePayFlags{PayCancel: true, PriceToPay: 50}, "cancelled", false},
		{"is_pay_full", servicePayFlags{IsPayFull: true, TotalPrice: 100, PriceToPay: 0}, "paid", true},
		{"fm_payments", servicePayFlags{HasPayment: true, TotalPrice: 100, PriceToPay: 100}, "paid", true},
		{"zero_due_with_total", servicePayFlags{TotalPrice: 1500, PriceToPay: 0}, "paid", true},
		{"free_zero", servicePayFlags{TotalPrice: 0, PriceToPay: 0}, "free", false},
		{"free_flag", servicePayFlags{FreePay: true, TotalPrice: 10, PriceToPay: 10}, "free", false},
		{"unpaid", servicePayFlags{TotalPrice: 2000, PriceToPay: 2000}, "unpaid", false},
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
		"DET", "BILL", "NAME", "CNT", "TOTAL", "TOPAY", "CANCEL", "AUTO", "FREE", "PAYFULL", "HASPAY", "PAYBAD",
	}
	mock.ExpectQuery(`(?s)FROM FM_BILLDET d[\s\S]*FM_BILL b`).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(int64(1), int64(10), "Криодеструкция бородавки", 1.0, 2500.0, 0.0, int64(0), int64(0), int64(0), int64(1), int64(0), int64(0)).
		AddRow(int64(2), int64(10), "Консультация", 1.0, 1500.0, 1500.0, int64(0), int64(0), int64(0), int64(0), int64(0), int64(0)).
		AddRow(int64(3), int64(11), "Перевязка", 1.0, 0.0, 0.0, int64(0), int64(0), int64(0), int64(0), int64(0), int64(0)).
		AddRow(int64(4), int64(12), "Отменённая услуга", 1.0, 500.0, 500.0, int64(1), int64(0), int64(0), int64(0), int64(0), int64(0)).
		AddRow(int64(5), int64(13), "Оплата через FM_PAYMENTS", 1.0, 800.0, 800.0, int64(0), int64(0), int64(0), int64(0), int64(1), int64(0)))

	got, err := loadVisitServicesDB(context.Background(), db, 7, 55, 0, sql.NullTime{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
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
	mock.ExpectQuery(`(?s)FROM PATDIREC p[\s\S]*PLANNING_CR_ID`).WillReturnRows(sqlmock.NewRows([]string{
		"ID", "TEXT", "CANCEL", "STATE", "CREATED", "READY",
	}).
		AddRow(int64(100), "ОАК", int64(0), 2, "2026-07-08 10:00:00", "2026-07-09 12:00:00").
		AddRow(int64(101), "Биохимия", int64(0), 0, "2026-06-23 09:00:00", nil).
		AddRow(int64(102), "", int64(0), 0, "2026-06-23 09:00:00", nil))

	got, err := loadVisitReferralsDB(context.Background(), db, 7, 55, 900, sql.NullTime{})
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

func TestVisitResult_AttachesServicesAndReferrals(t *testing.T) {
	prevS, prevR := loadVisitServices, loadVisitReferrals
	t.Cleanup(func() {
		loadVisitServices, loadVisitReferrals = prevS, prevR
	})
	loadVisitServices = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime) ([]VisitService, error) {
		return []VisitService{{
			BillDetID: 1, BillID: 2, Name: "Услуга", Quantity: 1,
			PaymentStatus: "paid", IsPaid: true, PaymentLabel: "Оплачено",
		}}, nil
	}
	loadVisitReferrals = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime) ([]VisitReferral, error) {
		return []VisitReferral{{PatdirecID: 9, Text: "ОАК", StatusLabel: "Создано"}}, nil
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-09-02 11:00", int64(106), "К", "П", "П", "", "X", int64(1),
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
