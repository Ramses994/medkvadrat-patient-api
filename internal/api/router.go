package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/config"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/consents"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/handler"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilotlk"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/ratelimit"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/service"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	"github.com/medkvadrat/medkvadrat-patient-api/web"
)

func NewRouter(cfg config.Config, svc *service.Services, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()

	healthH := handler.HealthHandler{Svc: svc}
	authH := handler.AuthHandler{Svc: svc, Logger: logger, CookieSecure: cfg.Auth.CookieSecure}
	doctorH := handler.DoctorHandler{Svc: svc, Logger: logger}
	patientH := handler.PatientHandler{Svc: svc, Logger: logger}
	wg := svc.WriteGuardDeps()
	scheduleH := handler.ScheduleHandler{Svc: svc, Logger: logger, WriteGuard: wg}
	catalogH := handler.CatalogHandler{Svc: svc, Logger: logger}
	bookingH := handler.BookingCatalogHandler{Svc: svc, Logger: logger, SlotTokenSecret: cfg.SlotTokenSecret}
	meH := handler.MeHandler{Svc: svc, Logger: logger, CancelMinHours: cfg.CancelMinHoursBefore, WaitlistExamIDs: cfg.WaitlistExamIDs, WriteGuard: wg}
	confirmationsH := handler.ConfirmationsHandler{Svc: svc, Logger: logger}
	consentStore := consents.New(svc.SQLite)
	remindersH := handler.RemindersHandler{Svc: svc, Logger: logger, Consents: consentStore}
	notificationsH := handler.NotificationsHandler{Svc: svc, Logger: logger, Consents: consentStore}
	consentsH := handler.BotConsentsHandler{
		Store: consentStore,
		Notify: func(ctx context.Context, patientID int64) (*int, error) {
			return repo.MessengerNotifyByPatient(ctx, svc.MSSQL, patientID)
		},
		Logger: logger,
	}
	adsExportH := handler.AdsExportHandler{Store: consentStore, Names: handler.NamesFromMedialog(svc.MSSQL), Logger: logger}
	dashboardH := handler.DashboardHandler{Svc: svc, Logger: logger}
	waitlistH := handler.WaitlistHandler{Svc: svc, Logger: logger}
	users := staff.New(svc.SQLite)
	dashboardPageH := handler.DashboardPageHandler{
		HTML:         web.DashboardHTML,
		Password:     cfg.Dashboard.Password,
		Secret:       []byte(cfg.Dashboard.Secret),
		SessionTTL:   cfg.Dashboard.SessionTTL,
		CookieSecure: cfg.Dashboard.CookieSecure,
		RateLimit:    ratelimit.NewStore(svc.SQLite),
		Logger:       logger,
		Users:        users,
	}
	staffH := handler.StaffHandler{Store: users, Logger: logger}
	pilotH := handler.PilotHandler{
		Store:   pilot.New(svc.SQLite),
		Patient: svc.Repos.Patient,
		Logger:  logger,
		Env: pilot.EnvAllowlists{
			BotLink:  append([]int64(nil), cfg.BotLinkAllowlistPatients...),
			Reminder: append([]int64(nil), cfg.ReminderAllowlistPatients...),
			LinkAll:  cfg.BotLinkAllowAll,
		},
	}
	pilotLKStore := pilotlk.New(svc.SQLite)
	svc.LKWhitelist = pilotLKStore
	pilotLKH := handler.PilotLKHandler{
		Store:     pilotLKStore,
		EnvPhones: append([]string(nil), cfg.Auth.PilotWhitelist...),
		Patient:   svc.Repos.Patient,
		Logger:    logger,
	}

	// Public
	mux.HandleFunc("GET /api/health", healthH.Health)
	mux.HandleFunc("POST /api/auth/otp/request", authH.OTPRequest)
	mux.Handle("POST /api/auth/otp/verify", webSameOrigin(cfg.Auth.WebOrigins, authH.OTPVerify))
	mux.Handle("POST /api/auth/otp/select-patient", webSameOrigin(cfg.Auth.WebOrigins, authH.OTPSelectPatient))
	mux.Handle("POST /api/auth/refresh", webSameOrigin(cfg.Auth.WebOrigins, authH.Refresh))
	mux.Handle("POST /api/auth/logout", webSameOrigin(cfg.Auth.WebOrigins, authH.Logout))
	mux.Handle("POST /api/auth/switch-card", webSameOrigin(cfg.Auth.WebOrigins, authH.SwitchCard))
	mux.HandleFunc("GET /api/auth/cards", authH.Cards)

	// Protected (step 1: protect all existing /api/* endpoints except /api/health)
	mux.HandleFunc("/api/schedule/changes", scheduleH.Changes)
	mux.HandleFunc("/api/doctors", doctorH.List)
	mux.HandleFunc("/api/patients/search", patientH.Search)
	mux.HandleFunc("/api/patients/lab-results", patientH.LabResults)
	mux.HandleFunc("/api/patients/lab-panels", patientH.LabPanels)
	mux.HandleFunc("GET /api/reminders/due", remindersH.Due)
	mux.HandleFunc("POST /api/notifications/new-bookings", notificationsH.NewBookings)
	mux.HandleFunc("GET /api/notifications/booking/{planning_id}", notificationsH.BookingByID)
	mux.HandleFunc("GET /api/dashboard/schedule", dashboardH.Schedule)

	// Patient JWT-protected (step 3)
	mux.HandleFunc("GET /api/catalog/specialties", catalogH.Specialties)
	mux.HandleFunc("GET /api/catalog/departments", catalogH.Departments)
	mux.HandleFunc("GET /api/catalog/doctors", catalogH.Doctors)
	mux.HandleFunc("GET /api/catalog/booking-options", bookingH.Options)
	mux.HandleFunc("GET /api/catalog/slots", bookingH.Slots)
	mux.HandleFunc("GET /api/me/profile", meH.Profile)
	mux.HandleFunc("GET /api/me/cards", meH.Cards)
	mux.HandleFunc("GET /api/me/appointments", meH.Appointments)
	mux.HandleFunc("GET /api/me/visits", meH.Visits)
	mux.HandleFunc("GET /api/me/visits/{planning_id}/result", meH.VisitResult)
	mux.HandleFunc("GET /api/me/charts/{motconsu_id}/result", meH.ChartResult)
	mux.HandleFunc("GET /api/me/studies", meH.Studies)
	mux.HandleFunc("GET /api/me/studies/{study_id}/file", meH.StudyFile)
	bookH := handler.BookingHandler{API: svc, Actor: tokenLabel(cfg.APIToken), LAN: middleware.AllowCIDRs{Nets: cidrNetsOrDefault(cfg)}}
	mux.HandleFunc("POST /api/me/appointments", bookH.Book)
	mux.HandleFunc("DELETE /api/me/appointments/{planning_id}", bookH.Cancel)
	mux.HandleFunc("GET /api/internal/write-ops", bookH.List)
	mux.HandleFunc("POST /api/internal/write-ops/{op_id}/resolve", bookH.Resolve)
	mux.HandleFunc("GET /api/me/lab-panels", meH.LabPanels)
	mux.HandleFunc("GET /api/calendar", meH.Calendar)

	// Server-to-server (API_TOKEN), same as /api/reminders/due.
	mux.HandleFunc("POST /api/internal/confirmations", confirmationsH.Upsert)
	mux.HandleFunc("GET /api/internal/bot-consents", consentsH.Get)
	mux.HandleFunc("POST /api/internal/bot-consents", consentsH.Post)
	mux.HandleFunc("GET /api/internal/pilot/bot-policy", pilotH.BotPolicy)

	// Staff dashboard (session cookie; not API_TOKEN)
	mux.HandleFunc("GET /dashboard/login", dashboardPageH.LoginForm)
	mux.Handle("POST /dashboard/login", middleware.RequireSameOrigin(http.HandlerFunc(dashboardPageH.LoginPost)))
	staffMW := middleware.RequireStaff{Secret: []byte(cfg.Dashboard.Secret), Lookup: users.ByID}
	mux.Handle("POST /dashboard/logout", staffMW.Wrap(middleware.RequireSameOrigin(http.HandlerFunc(dashboardPageH.Logout))))
	mux.Handle("GET /dashboard", staffMW.Wrap(http.HandlerFunc(dashboardPageH.Page)))
	mux.Handle("GET /dashboard/password", staffMW.Wrap(http.HandlerFunc(dashboardPageH.PasswordForm)))
	mux.Handle("POST /dashboard/password", staffMW.Wrap(middleware.RequireSameOrigin(http.HandlerFunc(dashboardPageH.PasswordPost))))
	mux.Handle("GET /dashboard/me", staffMW.Wrap(http.HandlerFunc(staffH.Me)))
	mux.Handle("GET /dashboard/data", staffMW.Wrap(http.HandlerFunc(dashboardH.Schedule)))
	mux.Handle("PATCH /dashboard/schedule/{planning_id}/call-mark", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(dashboardH.CallMark))))
	mux.Handle("GET /dashboard/waitlist", staffMW.Wrap(http.HandlerFunc(waitlistH.List)))
	mux.Handle("PATCH /dashboard/waitlist/{source}/{id}", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(waitlistH.Patch))))
	mux.Handle("GET /dashboard/staff", staffMW.Wrap(http.HandlerFunc(staffH.List)))
	mux.Handle("GET /dashboard/consents/ads.csv", staffMW.Wrap(http.HandlerFunc(adsExportH.AdsCSV)))
	mux.Handle("POST /dashboard/staff", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(staffH.Create))))
	mux.Handle("POST /dashboard/staff/{id}", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(staffH.Update))))
	mux.Handle("DELETE /dashboard/staff/{id}", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(staffH.Delete))))
	mux.Handle("GET /dashboard/pilot", staffMW.Wrap(http.HandlerFunc(pilotH.List)))
	mux.Handle("POST /dashboard/pilot", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(pilotH.Create))))
	mux.Handle("PATCH /dashboard/pilot/{patient_id}", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(pilotH.Patch))))
	mux.Handle("DELETE /dashboard/pilot/{patient_id}", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(pilotH.Delete))))
	mux.Handle("GET /dashboard/pilot-lk", staffMW.Wrap(http.HandlerFunc(pilotLKH.List)))
	mux.Handle("POST /dashboard/pilot-lk", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(pilotLKH.Create))))
	mux.Handle("DELETE /dashboard/pilot-lk/{id}", staffMW.Wrap(middleware.RequireDashboardMutation(http.HandlerFunc(pilotLKH.Delete))))

	cidrNets, err := middleware.ParseCIDRList(cfg.Dashboard.AllowedCIDRs)
	if err != nil || len(cidrNets) == 0 {
		if err != nil {
			logger.Error("invalid DASHBOARD_ALLOWED_CIDRS, using defaults", "err", err)
		}
		cidrNets, _ = middleware.ParseCIDRList([]string{"192.168.0.0/16", "127.0.0.1/32"})
	}
	cidr := middleware.AllowCIDRs{Nets: cidrNets}
	dashReady := middleware.RequireDashboardConfig{
		Password: cfg.Dashboard.Password,
		Secret:   []byte(cfg.Dashboard.Secret),
	}

	auth := middleware.Auth{Token: cfg.APIToken}
	reqPatient := middleware.RequirePatient{JWTSecret: []byte(cfg.JWT.Secret), Mode: cfg.Auth.Mode}
	var base http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dashboard") {
			dashReady.Wrap(cidr.Wrap(mux)).ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api/auth/switch-card" || r.URL.Path == "/api/auth/cards" {
			reqPatient.Wrap(mux).ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/auth/") || r.URL.Path == "/api/health" {
			mux.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/me/") || strings.HasPrefix(r.URL.Path, "/api/catalog/") || r.URL.Path == "/api/calendar" {
			reqPatient.Wrap(mux).ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			auth.RequireBearer(mux).ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})

	// Middleware chain (outermost last):
	// base → Recover → Logging → RequestID → CORS → NoStore
	// RequestID wraps Logging/Recover so the validated server id is on the same
	// request context those loggers read (including the panic path).
	// Logging stays outside Recover so a panic still emits the HTTP line; ServeMux
	// Pattern is copied back through inner WithContext helpers.
	var h http.Handler = base
	h = middleware.Recover(logger, h)
	h = middleware.Logging(logger, h)
	h = middleware.RequestID(h)
	h = middleware.CORS(cfg.CORSAllowedOrigins, h)
	h = middleware.NoStore([]string{"/api/auth/", "/api/me/", "/api/calendar"}, h)

	return h
}

// webSameOrigin accepts web cabinet requests from an Origin in LK_WEB_ORIGINS only.
// Requests without X-LK-Client: web pass through unchanged. Dashboard same-origin is separate.
func webSameOrigin(allowed []string, next http.HandlerFunc) http.Handler {
	guarded := middleware.RequireWebOrigin(allowed, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handler.IsWebClient(r) {
			guarded.ServeHTTP(w, r)
			return
		}
		next(w, r)
	})
}

func tokenLabel(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return "dev"
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:4])
}

func cidrNetsOrDefault(cfg config.Config) []*net.IPNet {
	nets, err := middleware.ParseCIDRList(cfg.Dashboard.AllowedCIDRs)
	if err != nil || len(nets) == 0 {
		nets, _ = middleware.ParseCIDRList([]string{"192.168.0.0/16", "127.0.0.1/32"})
	}
	return nets
}
