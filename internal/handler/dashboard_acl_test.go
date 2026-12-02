package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/confirmations"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
)

type aclDashboardSvc struct{}

func (aclDashboardSvc) DashboardSchedule(ctx context.Context, date time.Time) (repo.DashboardSchedule, error) {
	return repo.DashboardSchedule{
		Date: "2026-06-26",
		Branches: []repo.DashboardBranchSchedule{
			{
				BranchID: 106, BranchCode: "Каширка", Name: "Каширка",
				Appointments: []repo.DashboardAppointment{{
					PlanningID: 1, PatientID: 9, PatientName: "Пациент", DoctorName: "Врач А", DoctorID: 10,
					Time: "09:00",
					OtherAppointments: []repo.OtherAppointment{
						{PlanningID: 2, Time: "11:00", DoctorName: "Врач Б", DoctorID: 11, BranchID: 3},
						{PlanningID: 3, Time: "12:00", DoctorName: "Врач В", DoctorID: 12, BranchID: 106},
					},
				}},
			},
			{
				BranchID: 3, BranchCode: "Куркино", Name: "Куркино",
				Appointments: []repo.DashboardAppointment{{
					PlanningID: 2, PatientID: 9, PatientName: "Пациент", DoctorName: "Врач Б", DoctorID: 11, Time: "11:00",
				}},
			},
		},
	}, nil
}

func (aclDashboardSvc) ApplyScheduleCallMark(ctx context.Context, planningID int64, version int, mark, noteCode, updatedBy string) (confirmations.ScheduleCallMark, error) {
	return confirmations.ScheduleCallMark{}, nil
}

func TestSchedule_OtherAppointmentsRespectBranchACL(t *testing.T) {
	h := DashboardHandler{Svc: aclDashboardSvc{}, Now: dashboardNow}
	req := httptest.NewRequest(http.MethodGet, "/dashboard/data?date=2026-06-26", nil)
	req = req.WithContext(staff.WithPrincipal(req.Context(), staff.Principal{
		ID: 2, Login: "kash", Role: staff.RoleRegistrar, BranchIDs: []int{106}, SessionVersion: 1,
	}))
	rr := httptest.NewRecorder()
	h.Schedule(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			Branches []struct {
				BranchID     int `json:"branch_id"`
				Appointments []struct {
					PlanningID        int64 `json:"planning_id"`
					OtherAppointments []struct {
						PlanningID int64 `json:"planning_id"`
						BranchID   int   `json:"branch_id"`
					} `json:"other_appointments"`
				} `json:"appointments"`
			} `json:"branches"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.Branches) != 1 || body.Data.Branches[0].BranchID != 106 {
		t.Fatalf("branches=%+v", body.Data.Branches)
	}
	others := body.Data.Branches[0].Appointments[0].OtherAppointments
	if len(others) != 1 || others[0].PlanningID != 3 || others[0].BranchID != 106 {
		t.Fatalf("other_appointments leaked: %+v", others)
	}
}

func TestCallMarkErrClass_NoRawPayload(t *testing.T) {
	if got := callMarkErrClass(context.Canceled); got != "canceled" {
		t.Fatalf("canceled=%q", got)
	}
	if got := callMarkErrClass(context.DeadlineExceeded); got != "timeout" {
		t.Fatalf("timeout=%q", got)
	}
	const pdn = "ФИО Иванов телефон 89001112233 код XYZ"
	got := callMarkErrClass(errorsNew(pdn))
	if got != "internal" {
		t.Fatalf("class=%q", got)
	}
	if got == pdn {
		t.Fatal("must not echo synthetic PDN")
	}
}

// errorsNew avoids importing fmt just for one test helper message.
func errorsNew(msg string) error { return &simpleErr{msg} }

type simpleErr struct{ s string }

func (e *simpleErr) Error() string { return e.s }
