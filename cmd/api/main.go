package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/api"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/config"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/db"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/logging"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/poll"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/service"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staffsession"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		// config.Load already prints a safe message via stderr when it can.
		os.Exit(1)
	}

	logger := logging.New(cfg.LogLevel)
	logger.Info("AUTH_PILOT_WHITELIST loaded", "count", len(cfg.Auth.PilotWhitelist))
	if msg := config.AuthModeWarning(cfg.Auth.Mode); msg != "" {
		logger.Warn(msg)
	}
	if days, clamped := config.ClampBookingMaxDays(cfg.BookingMaxDays); clamped {
		logger.Warn("BOOKING_MAX_DAYS above 14, using 14", "configured", cfg.BookingMaxDays)
		cfg.BookingMaxDays = days
	}
	if strings.TrimSpace(cfg.Dashboard.Password) == "" || staffsession.WeakSecret([]byte(cfg.Dashboard.Secret)) {
		logger.Warn("WARNING: dashboard disabled — DASHBOARD_PASSWORD empty or DASHBOARD_SECRET shorter than 32 bytes")
	}
	if msg := staff.BootstrapPasswordWarning(cfg.Dashboard.Password); msg != "" {
		logger.Warn(msg)
	}

	mssql, err := db.OpenMSSQL(cfg.MSSQL)
	if err != nil {
		logger.Error("mssql connect failed", "err", err)
		os.Exit(1)
	}
	mssqlWrite, err := db.OpenMSSQLRW(cfg.MSSQL)
	if err != nil {
		logger.Error("mssql rw connect failed", "err", err)
		os.Exit(1)
	}

	sqlite, err := db.OpenSQLite(cfg.SQLite.Path)
	if err != nil {
		logger.Error("sqlite connect failed", "err", err)
		os.Exit(1)
	}

	if err := store.Migrate(ctxBackground(), sqlite); err != nil {
		logger.Error("sqlite migrate failed", "err", err)
		os.Exit(1)
	}
	if _, err := staff.EnsureFirstAdmin(ctxBackground(), sqlite, cfg.Dashboard.AdminLogin, cfg.Dashboard.Password); err != nil {
		logger.Error("staff admin bootstrap failed", "err", err)
		os.Exit(1)
	}
	if n, err := store.PurgeClosedWaitlist(ctxBackground(), sqlite, time.Now().UTC()); err != nil {
		logger.Error("waitlist purge failed", "err", err)
		os.Exit(1)
	} else if n > 0 {
		logger.Info("waitlist purged", "count", n)
	}

	repos := repo.New(mssql)
	defaultModelsID := service.ParseDefaultModelsID(os.Getenv("DEFAULT_MODELS_ID"))
	services := service.New(mssql, mssqlWrite, sqlite, repos, logger, defaultModelsID, cfg)
	if cfg.MaxBotInternalURL != "" && cfg.BotInternalToken != "" {
		services.MaxOTP = &maxbot.Client{BaseURL: cfg.MaxBotInternalURL, Token: cfg.BotInternalToken}
	}
	services.RefreshBookingPairs(ctxBackground())
	services.RefreshRWLanguage(ctxBackground())

	router := api.NewRouter(cfg, services, logger)

	server := &http.Server{
		Addr:              cfg.HTTP.ListenAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				services.RefreshBookingPairs(context.Background())
				services.RefreshRWLanguage(context.Background())
			}
		}
	}()

	// Start polling (best-effort, logs only for now).
	poller := poll.NewMotconsuPoller(services, logger, cfg.PollInterval)
	if cfg.MotconsuPollEnabled {
		if err := poller.Start(ctx); err != nil {
			logger.Error("poller start failed", "err", err)
			os.Exit(1)
		}
	} else {
		logger.Info("motconsu poller disabled")
	}

	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n, err := store.PurgeClosedWaitlist(context.Background(), sqlite, time.Now().UTC())
				if err != nil {
					logger.Error("waitlist daily purge failed", "err", err)
					continue
				}
				logger.Info("waitlist purged", "count", n)
			}
		}
	}()

	services.StartWriteMaintenance(ctx)

	go func() {
		logger.Info("http server starting", "addr", cfg.HTTP.ListenAddr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	logger.Info("http server shutting down")
	_ = server.Shutdown(shutdownCtx)
	// StopOTPMail finishes undelivered OTP cleanup before SQLite is closed below.
	if err := services.StopOTPMail(shutdownCtx); err != nil {
		logger.Warn("otp email queue not drained before shutdown")
	}
	logger.Info("poller stopping")
	poller.Stop()
	logger.Info("db closing")
	_ = mssql.Close()
	if mssqlWrite != nil {
		_ = mssqlWrite.Close()
	}
	_ = sqlite.Close()
}

func ctxBackground() context.Context { return context.Background() }
