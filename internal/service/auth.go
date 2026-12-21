package service

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/apperr"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/auth"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/config"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/handler"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/maxbot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/ratelimit"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

func (s *Services) OTPRequest(ctx context.Context, phoneRaw string, ipRaw string, channelRaw string) (handler.OTPRequestResult, error) {
	now := time.Now()
	phone := normalizePhone(phoneRaw)
	if phone == "" {
		return handler.OTPRequestResult{}, apperr.New(http.StatusBadRequest, "VALIDATION", "Введите телефон в формате +7 999 123-45-67")
	}
	channel, err := normalizeOTPChannel(channelRaw)
	if err != nil {
		return handler.OTPRequestResult{}, err
	}
	// Best-effort purge of finished/expired OTP rows (keeps SQLite candidate JSON short-lived).
	if _, err := otp.NewRepo(s.SQLite).DeleteExpired(ctx, now); err != nil {
		s.Logger.Error("otp cleanup failed", "class", "otp_cleanup")
	}

	pilot := s.Config.Auth.Mode == "pilot"
	if s.Config.Auth.WhitelistRequired() {
		allowed := inList(s.Config.Auth.PilotWhitelist, phone)
		if !allowed && s.LKWhitelist != nil {
			ok, err := s.LKWhitelist.Allows(ctx, s.Config.Auth.PilotWhitelist, phone)
			if err != nil {
				s.Logger.Error("lk whitelist lookup failed", "class", "pilot_lk_allow_failed")
				return handler.OTPRequestResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
			}
			allowed = ok
		}
		if !allowed {
			return handler.OTPRequestResult{}, apperr.New(http.StatusForbidden, "PILOT_ONLY", "Личный кабинет пока недоступен")
		}
	}
	if pilot && !config.ValidPilotCode(s.Config.Auth.PilotCode) {
		s.Logger.Error("otp pilot code is not configured", "hint", "set AUTH_PILOT_CODE")
		return handler.OTPRequestResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}

	ip := normalizeIP(ipRaw)
	rl := s.rateGate()
	window := time.Duration(s.Config.OTP.RateWindowSeconds) * time.Second
	if window <= 0 {
		window = 15 * time.Minute
	}
	phoneLimit := s.Config.OTP.RatePhoneLimit
	if phoneLimit <= 0 {
		phoneLimit = 5
	}
	ipLimit := s.Config.OTP.RateIPLimit
	if ipLimit <= 0 {
		ipLimit = 10
	}
	maxAttemptLimit := s.Config.OTP.RateMaxAttemptLimit
	if maxAttemptLimit <= 0 {
		maxAttemptLimit = 20
	}

	if s.Config.Auth.Mode != "dev" {
		// Separate IP budgets so failed MAX attempts do not starve email fallback.
		ipKey := "email:" + ip
		if channel == otpChannelMax {
			ipKey = "max:" + ip
		}
		ok, err := rl.Allow(ctx, "otp_ip", ipKey, window, ipLimit, now)
		if err != nil {
			s.Logger.Error("otp rate store failed", "channel", channel, "class", "rate_store")
			return handler.OTPRequestResult{}, errRateLimitStore()
		}
		if !ok {
			s.Logger.Info("otp.send.audit", "channel", channel, "outcome", "rate_limited")
			return handler.OTPRequestResult{}, apperr.New(http.StatusTooManyRequests, "RATE_LIMITED", "Слишком много запросов, попробуйте позже")
		}
		if channel == otpChannelMax {
			ok, err = rl.Allow(ctx, "otp_max_attempt", phone, window, maxAttemptLimit, now)
			if err != nil {
				s.Logger.Error("otp rate store failed", "channel", channel, "class", "rate_store")
				return handler.OTPRequestResult{}, errRateLimitStore()
			}
			if !ok {
				s.Logger.Info("otp.send.audit", "channel", channel, "outcome", "rate_limited")
				return handler.OTPRequestResult{}, apperr.New(http.StatusTooManyRequests, "RATE_LIMITED", "Слишком много запросов, попробуйте позже")
			}
		}
	}

	if channel == otpChannelMax {
		return s.otpRequestMax(ctx, phone, now, window, phoneLimit, rl)
	}
	return s.otpRequestEmail(ctx, phone, now, pilot, window, phoneLimit, rl)
}

func (s *Services) rateGate() OTPRateGate {
	if s.RateGate != nil {
		return s.RateGate
	}
	return ratelimit.NewStore(s.SQLite)
}

const (
	otpChannelEmail = "email"
	otpChannelMax   = "max"
)

func normalizeOTPChannel(raw string) (string, error) {
	c := strings.ToLower(strings.TrimSpace(raw))
	if c == "" {
		return otpChannelEmail, nil
	}
	if c == otpChannelEmail || c == otpChannelMax {
		return c, nil
	}
	return "", apperr.New(http.StatusBadRequest, "VALIDATION", "channel: укажите email или max")
}

func (s *Services) otpRequestEmail(ctx context.Context, phone string, now time.Time, pilot bool, window time.Duration, phoneLimit int, rl OTPRateGate) (handler.OTPRequestResult, error) {
	pats, err := s.Repos.Patient.OTPPatientsByPhone(ctx, phone)
	if err != nil {
		s.Logger.Error("otp patients query failed", "class", "patient_read", "channel", otpChannelEmail)
		return handler.OTPRequestResult{}, apperr.New(http.StatusBadGateway, "INTERNAL", "Не получилось связаться с клиникой, попробуйте ещё раз через минуту")
	}
	pats = repo.FilterAdultOTPPatients(pats, now)
	// Decide delivery before grouping: recipient-less groups are only for opaque pilot
	// (no SMTP). Real SMTP keeps mailbox groups with deliverable addresses only.
	mailViaSMTP := s.smtpConfigured()
	usePilotCode := pilot && !mailViaSMTP
	groups := groupOTPProfiles(pats, usePilotCode)
	for _, p := range pats {
		if strings.TrimSpace(p.Email) == "" {
			continue
		}
		s.Logger.Info("otp.send.audit",
			"patient_id", p.PatientID,
			"channel", "email",
			"not_send_mailing", p.NotSendMailingSMS,
			"send_auto_email", p.SendAutoEmail,
		)
	}
	if len(groups) == 0 && s.Config.Auth.Mode == "dev" {
		s.Logger.Warn(
			"otp request has no address: patient not found or email missing",
			"hint", "set PATIENTS.EMAIL on dev MSSQL",
		)
	}
	// Without SMTP, opaque pilot code is phone-scoped: merge every adult card into one group
	// so one code unlocks the profile chooser for the whole phone (not a single mailbox).
	if usePilotCode && len(groups) != 1 {
		if len(pats) == 0 {
			s.Logger.Warn("otp pilot request has no address", "reason", "no_card")
			groups = nil
		} else {
			merged := &otpProfileGroup{}
			for _, p := range pats {
				merged.candidates = append(merged.candidates, otpCandidateFromPatient(p))
			}
			groups = []*otpProfileGroup{merged}
		}
	}

	secret := s.otpHMACSecret()
	addresses := make([]otp.AddressGroup, 0, len(groups))
	codes := make([]string, 0, len(groups))
	for _, g := range groups {
		code := s.Config.Auth.PilotCode
		if !usePilotCode {
			c, err := uniqueOTPCode(codes)
			if err != nil {
				return handler.OTPRequestResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
			}
			code = c
		}
		codes = append(codes, code)
		addresses = append(addresses, otp.AddressGroup{
			CodeHash:     otp.HashCodeHMAC(code, secret),
			Candidates:   g.candidates,
			RecipientKey: otp.MailboxRecipientKey(secret, g.email),
		})
	}

	var reservationID int64
	if s.Config.Auth.Mode != "dev" && rl != nil {
		id, allowed, rerr := rl.Reserve(ctx, "otp_phone", phone, window, phoneLimit, now)
		if rerr != nil {
			s.Logger.Error("otp rate store failed", "channel", otpChannelEmail, "class", "rate_store")
			return handler.OTPRequestResult{}, errRateLimitStore()
		}
		if !allowed {
			s.Logger.Info("otp.send.audit", "channel", otpChannelEmail, "outcome", "rate_limited")
			return handler.OTPRequestResult{}, apperr.New(http.StatusTooManyRequests, "RATE_LIMITED", "Слишком много запросов, попробуйте позже")
		}
		reservationID = id
	}

	ttl := s.otpTTL()
	expiresAt := now.Add(time.Duration(ttl) * time.Second)
	deliveryTag := "email"
	if usePilotCode {
		deliveryTag = "pilot"
	}
	reqID, err := s.createOTPRequest(ctx, phone, addresses, expiresAt, pilot, deliveryTag)
	if err != nil {
		s.releaseReservationBestEffort(ctx, reservationID, otpChannelEmail, "")
		return handler.OTPRequestResult{}, err
	}

	mailed := false
	if !usePilotCode {
		recipients := make([]otpMailRecipient, 0, len(groups))
		for i, g := range groups {
			if g.email == "" {
				continue
			}
			recipients = append(recipients, otpMailRecipient{email: g.email, code: codes[i]})
		}
		if len(recipients) == 0 {
			s.cleanupEmailDelivery(ctx, reqID, reservationID)
			if len(pats) > 0 {
				s.Logger.Info("otp.send.audit", "channel", otpChannelEmail, "outcome", "email_missing", "request_id", reqID)
				return handler.OTPRequestResult{}, apperr.New(http.StatusUnprocessableEntity, "EMAIL_MISSING", "В медицинской карте не указан e-mail. Выберите вход через MAX.")
			}
			// No adult card / nothing to mail: do not claim email delivery.
			s.Logger.Info("otp.send.audit", "channel", otpChannelEmail, "outcome", "skipped_no_card")
			return handler.OTPRequestResult{
				RequestID: reqID,
				TTL:       ttl,
				Message:   otpEmailNoDeliveryMessage,
				Delivery:  otpDeliveryNone,
			}, nil
		}
		if err := s.deliverOTPMail(ctx, otpMailJob{
			requestID:     reqID,
			reservationID: reservationID,
			recipients:    recipients,
			expiresAt:     expiresAt,
		}); err != nil {
			return handler.OTPRequestResult{}, err
		}
		mailed = true
		key := ""
		if len(addresses) == 1 && len(groups) == 1 {
			key = otp.MailboxRecipientKey(s.otpHMACSecret(), groups[0].email)
		}
		if err := s.persistOTPDelivery(ctx, reqID, addresses, len(addresses), nil, key); err != nil {
			s.cleanupEmailDelivery(ctx, reqID, reservationID)
			s.Logger.Error("otp request bind failed", "request_id", reqID, "channel", otpChannelEmail, "class", "otp_store")
			return handler.OTPRequestResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		}
	}

	res := handler.OTPRequestResult{
		RequestID: reqID,
		TTL:       ttl,
		Message:   otpSentMessage,
		Delivery:  otpDeliveryNone,
	}
	if usePilotCode {
		res.Message = otpPilotMessage
		res.Delivery = "pilot"
	} else if mailed {
		res.Delivery = "email"
	}
	return res, nil
}

func (s *Services) smtpConfigured() bool {
	return strings.TrimSpace(s.Config.SMTP.Host) != ""
}

func (s *Services) otpRequestMax(ctx context.Context, phone string, now time.Time, window time.Duration, phoneLimit int, rl OTPRateGate) (handler.OTPRequestResult, error) {
	pats, err := s.Repos.Patient.OTPPatientsByPhone(ctx, phone)
	if err != nil {
		s.Logger.Error("otp patients query failed", "class", "patient_read", "channel", otpChannelMax)
		return handler.OTPRequestResult{}, apperr.New(http.StatusBadGateway, "INTERNAL", "Не получилось связаться с клиникой, попробуйте ещё раз через минуту")
	}
	pats = repo.FilterAdultOTPPatients(pats, now)
	allowed := make([]int64, 0, len(pats))
	byID := map[int64]repo.OTPPatient{}
	for _, p := range pats {
		allowed = append(allowed, p.PatientID)
		byID[p.PatientID] = p
	}
	if len(allowed) == 0 {
		// No adult card: do not claim a MAX delivery; UI offers e-mail instead.
		s.Logger.Info("otp.send.audit", "channel", "max", "outcome", "skipped_no_card")
		ttl := s.otpTTL()
		reqID, err := s.createOTPRequest(ctx, phone, nil, now.Add(time.Duration(ttl)*time.Second), s.Config.Auth.Mode == "pilot", otpDeliveryNone)
		if err != nil {
			return handler.OTPRequestResult{}, err
		}
		return handler.OTPRequestResult{
			RequestID: reqID,
			TTL:       ttl,
			Message:   otpMaxNoDeliveryMessage,
			Delivery:  otpDeliveryNone,
		}, nil
	}

	ttl := s.otpTTL()
	expiresAt := now.Add(time.Duration(ttl) * time.Second)

	var reservationID int64
	if s.Config.Auth.Mode != "dev" && rl != nil {
		id, ok, rerr := rl.Reserve(ctx, "otp_phone", phone, window, phoneLimit, now)
		if rerr != nil {
			s.Logger.Error("otp rate store failed", "channel", otpChannelMax, "class", "rate_store")
			return handler.OTPRequestResult{}, errRateLimitStore()
		}
		if !ok {
			s.Logger.Info("otp.send.audit", "channel", otpChannelMax, "outcome", "rate_limited")
			return handler.OTPRequestResult{}, apperr.New(http.StatusTooManyRequests, "RATE_LIMITED", "Слишком много запросов, попробуйте позже")
		}
		reservationID = id
	}

	bindings, bindErr := s.listMaxOTPBindings(ctx, phone, allowed)
	if bindErr != nil {
		s.releaseReservationBestEffort(ctx, reservationID, otpChannelMax, "")
		if errors.Is(bindErr, maxbot.ErrNotLinked) {
			s.Logger.Info("otp.send.audit", "channel", "max", "outcome", "not_linked")
			return handler.OTPRequestResult{}, apperr.New(http.StatusNotFound, "MAX_NOT_LINKED", "Нет подтверждённой привязки MAX. Войдите по e-mail.")
		}
		s.Logger.Info("otp.send.audit", "channel", "max", "outcome", "failed")
		return handler.OTPRequestResult{}, apperr.New(http.StatusServiceUnavailable, "MAX_UNAVAILABLE", "MAX временно недоступен. Получите код на e-mail.")
	}

	// Placeholder row before deliver so a cancelled HTTP request still has something to clean up.
	reqID, err := s.createOTPRequest(ctx, phone, []otp.AddressGroup{}, expiresAt, s.Config.Auth.Mode == "pilot", "max")
	if err != nil {
		s.releaseReservationBestEffort(ctx, reservationID, otpChannelMax, "")
		return handler.OTPRequestResult{}, err
	}

	// Freeze recipient count before delivery: every confirmed binding, including later failures.
	recipientCount := len(bindings)
	// Independent confirmation per MAX user_id: unique code + that recipient's confirmed cards only.
	final := make([]otp.AddressGroup, 0, len(bindings))
	takenCodes := make([]string, 0, len(bindings))
	var primaryPatient int64
	deliverFailures := 0
	for _, b := range bindings {
		if b.UserID <= 0 || len(b.PatientIDs) == 0 {
			deliverFailures++
			continue
		}
		code, cerr := uniqueOTPCode(takenCodes)
		if cerr != nil {
			s.cleanupMaxOTPFailure(ctx, reqID, reservationID)
			return handler.OTPRequestResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		}
		takenCodes = append(takenCodes, code)
		delivered, deliverErr := s.deliverMaxOTP(ctx, phone, code, ttl, b.UserID, b.PatientIDs)
		if deliverErr != nil {
			deliverFailures++
			continue
		}
		if delivered.UserID != b.UserID {
			deliverFailures++
			continue
		}
		// Candidates = binding ∩ delivery ∩ adult phone cards. Unexpected delivery expansion rejects the group.
		bindingSet := make(map[int64]struct{}, len(b.PatientIDs))
		for _, id := range b.PatientIDs {
			bindingSet[id] = struct{}{}
		}
		deliveredIDs := delivered.PatientIDs
		if len(deliveredIDs) == 0 && delivered.PatientID > 0 {
			deliveredIDs = []int64{delivered.PatientID}
		}
		if len(deliveredIDs) == 0 {
			deliverFailures++
			continue
		}
		expanded := false
		deliveredSet := make(map[int64]struct{}, len(deliveredIDs))
		for _, id := range deliveredIDs {
			if _, ok := bindingSet[id]; !ok {
				expanded = true
				break
			}
			deliveredSet[id] = struct{}{}
		}
		if expanded {
			deliverFailures++
			continue
		}
		cands := make([]otp.CandidatesItem, 0, len(b.PatientIDs))
		for _, id := range b.PatientIDs {
			if _, ok := deliveredSet[id]; !ok {
				continue
			}
			p, ok := byID[id]
			if !ok {
				continue
			}
			cands = append(cands, otpCandidateFromPatient(p))
		}
		if len(cands) == 0 {
			deliverFailures++
			continue
		}
		if primaryPatient == 0 {
			primaryPatient = cands[0].PatientID
		}
		final = append(final, otp.AddressGroup{
			CodeHash:     otp.HashCodeHMAC(code, s.otpHMACSecret()),
			Candidates:   cands,
			UserID:       b.UserID,
			RecipientKey: otp.MaxRecipientKey(b.UserID),
		})
	}
	if len(final) == 0 {
		s.cleanupMaxOTPFailure(ctx, reqID, reservationID)
		if deliverFailures > 0 {
			s.Logger.Info("otp.send.audit", "channel", "max", "outcome", "failed", "recipients", recipientCount, "deliver_failures", deliverFailures)
			return handler.OTPRequestResult{}, apperr.New(http.StatusServiceUnavailable, "MAX_UNAVAILABLE", "MAX временно недоступен. Получите код на e-mail.")
		}
		s.Logger.Info("otp.send.audit", "channel", "max", "outcome", "not_linked", "recipients", recipientCount)
		return handler.OTPRequestResult{}, apperr.New(http.StatusNotFound, "MAX_NOT_LINKED", "Нет подтверждённой привязки MAX. Войдите по e-mail.")
	}

	key := ""
	if len(final) == 1 {
		key = otp.MaxRecipientKey(final[0].UserID)
	}
	excluded := undeliveredBindingAdults(bindings, byID, final)
	if err := s.persistOTPDelivery(ctx, reqID, final, recipientCount, excluded, key); err != nil {
		s.cleanupMaxOTPFailure(ctx, reqID, reservationID)
		s.Logger.Error("otp request bind failed", "request_id", reqID, "channel", otpChannelMax, "class", "otp_store")
		return handler.OTPRequestResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	s.Logger.Info("otp.send.audit", "channel", "max", "outcome", "sent", "patient_id", primaryPatient, "recipients", recipientCount, "delivered", len(final), "deliver_failures", deliverFailures)

	return handler.OTPRequestResult{
		RequestID: reqID,
		TTL:       ttl,
		Message:   otpMaxSentMessage,
		Delivery:  "max",
	}, nil
}

func (s *Services) listMaxOTPBindings(ctx context.Context, phone string, allowed []int64) ([]maxbot.OTPBinding, error) {
	if s.MaxOTP == nil {
		return nil, maxbot.ErrUnavailable
	}
	return s.MaxOTP.ListBindings(ctx, phone, allowed)
}

func (s *Services) deliverMaxOTP(ctx context.Context, phone, code string, ttl int, userID int64, allowed []int64) (maxbot.DeliverResult, error) {
	if s.MaxOTP == nil {
		return maxbot.DeliverResult{}, maxbot.ErrUnavailable
	}
	return s.MaxOTP.Deliver(ctx, phone, code, ttl, userID, allowed)
}

func (s *Services) deleteOTPRequestBestEffort(parent context.Context, requestID, channel string) {
	if requestID == "" {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if err := otp.NewRepo(s.SQLite).Delete(cleanCtx, requestID); err != nil {
		s.Logger.Error("otp request cleanup failed", "request_id", requestID, "channel", channel, "class", "rate_store")
	}
}

func (s *Services) releaseReservationBestEffort(parent context.Context, reservationID int64, channel, requestID string) {
	if reservationID <= 0 {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if err := s.rateGate().Release(cleanCtx, reservationID); err != nil {
		s.Logger.Error("otp reservation release failed", "request_id", requestID, "channel", channel, "class", "rate_store")
	}
}

func (s *Services) cleanupMaxOTPFailure(parent context.Context, requestID string, reservationID int64) {
	s.deleteOTPRequestBestEffort(parent, requestID, otpChannelMax)
	s.releaseReservationBestEffort(parent, reservationID, otpChannelMax, requestID)
}

func errRateLimitStore() error {
	return apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
}

func (s *Services) createOTPRequest(ctx context.Context, phone string, addresses []otp.AddressGroup, expiresAt time.Time, whitelisted bool, issuedDelivery string) (string, error) {
	reqID, err := auth.NewJTI()
	if err != nil {
		return "", apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	if addresses == nil {
		addresses = []otp.AddressGroup{}
	}
	candJSON, err := json.Marshal(addresses)
	if err != nil {
		return "", apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	hashJSON, err := json.Marshal(codeHashes(addresses))
	if err != nil {
		return "", apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	row := otp.RequestRow{
		RequestID:      reqID,
		Phone:          phone,
		CodeHash:       string(hashJSON),
		CandidatesJSON: string(candJSON),
		Attempts:       0,
		ExpiresAt:      expiresAt,
		Whitelisted:    whitelisted,
		Format:         otp.FormatAddresses,
		IssuedMode:     s.Config.Auth.Mode,
		IssuedDelivery: issuedDelivery,
	}
	if err := otp.NewRepo(s.SQLite).Create(ctx, row); err != nil {
		s.Logger.Error("otp request insert failed", "class", "otp_store")
		return "", apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	return reqID, nil
}

// persistOTPDelivery locks scope after MAX or email delivery.
// One delivered group is family; more than one is direct and must never be flipped later.
// recipientCount is the pre-delivery recipient total (bindings or mailboxes), including failures.
// A sole recipient may set recipientKey here. Direct keeps whatever key was passed (often empty
// until LockAddress records the confirmed recipient). excluded lists adults withheld from expand.
func (s *Services) persistOTPDelivery(ctx context.Context, requestID string, groups []otp.AddressGroup, recipientCount int, excluded []int64, recipientKey string) error {
	scope := otp.AccessScopeDirect
	if len(groups) == 1 {
		scope = otp.AccessScopeFamily
	}
	baseline := make([]int64, 0)
	seen := map[int64]struct{}{}
	for _, g := range groups {
		for _, c := range g.Candidates {
			if _, ok := seen[c.PatientID]; ok {
				continue
			}
			seen[c.PatientID] = struct{}{}
			baseline = append(baseline, c.PatientID)
		}
	}
	candJSON, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	hashJSON, err := json.Marshal(codeHashes(groups))
	if err != nil {
		return err
	}
	return otp.NewRepo(s.SQLite).SetCandidates(ctx, requestID, otp.DeliveryLock{
		CodeHash:       string(hashJSON),
		CandidatesJSON: string(candJSON),
		AccessScope:    scope,
		RecipientKey:   recipientKey,
		RecipientCount: recipientCount,
		BaselineIDs:    baseline,
		ExcludedIDs:    excluded,
	})
}

func undeliveredBindingAdults(bindings []maxbot.OTPBinding, adults map[int64]repo.OTPPatient, delivered []otp.AddressGroup) []int64 {
	got := map[int64]struct{}{}
	for _, g := range delivered {
		for _, c := range g.Candidates {
			got[c.PatientID] = struct{}{}
		}
	}
	var out []int64
	seen := map[int64]struct{}{}
	for _, b := range bindings {
		for _, id := range b.PatientIDs {
			if _, adult := adults[id]; !adult {
				continue
			}
			if _, ok := got[id]; ok {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

var spendOTPAttempt = func(r *otp.Repo, ctx context.Context, requestID string) (bool, error) {
	return r.SpendAttempt(ctx, requestID)
}

func (s *Services) otpHMACSecret() string {
	secret := s.Config.OTP.HMACSecret
	if secret == "" {
		return "dev"
	}
	return secret
}

func (s *Services) otpTTL() int {
	ttl := s.Config.OTP.TTLSeconds
	if ttl <= 0 {
		return 300
	}
	return ttl
}

func (s *Services) OTPVerify(ctx context.Context, requestID, code string) (handler.OTPVerifyResult, error) {
	return s.otpVerify(ctx, auth.ClientMobile, requestID, code, "")
}

// WebOTPVerify is OTPVerify for the web cabinet: the refresh token gets the web lifetime and binding.
// previousRefresh is the current lk_refresh cookie, if any; a live prior web session is revoked on login.
func (s *Services) WebOTPVerify(ctx context.Context, requestID, code, previousRefresh string) (handler.OTPVerifyResult, error) {
	return s.otpVerify(ctx, auth.ClientWeb, requestID, code, previousRefresh)
}

func (s *Services) otpVerify(ctx context.Context, client auth.Client, requestID, code, previousRefresh string) (handler.OTPVerifyResult, error) {
	now := time.Now()
	otpRepo := otp.NewRepo(s.SQLite)
	row, err := otpRepo.Get(ctx, requestID)
	if err != nil {
		if err == sql.ErrNoRows {
			return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
		}
		return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	if s.staleOTPRow(row) {
		return handler.OTPVerifyResult{}, errOTPStale()
	}
	if otpTimeExpired(now, row.ExpiresAt) {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_EXPIRED", "Код истёк, запросите новый")
	}
	if row.UsedAt.Valid {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	spent, err := spendOTPAttempt(otpRepo, ctx, requestID)
	if err != nil {
		s.Logger.Error("otp attempt update failed", "class", "otp_store")
		return handler.OTPVerifyResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	if !spent {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_ATTEMPTS_EXCEEDED", "Слишком много попыток, запросите новый код")
	}
	secret := s.Config.OTP.HMACSecret
	if secret == "" {
		secret = "dev"
	}
	groups, err := otp.DecodeAddresses(row)
	if err != nil {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	matched, n := matchAddress(groups, otp.HashCodeHMAC(code, secret))
	if n != 1 {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	// select_token / one-shot login is scoped to the confirmed address group only.
	// Proving one mailbox must not unlock adults from another mailbox on the same phone.
	if !row.VerifiedAt.Valid {
		locked, err := otpRepo.LockAddress(ctx, requestID, matched, confirmedRecipientKey(row.IssuedDelivery, matched), now)
		if err != nil {
			return handler.OTPVerifyResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		}
		if !locked {
			row, err = otpRepo.Get(ctx, requestID)
			if err != nil || row.UsedAt.Valid {
				return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
			}
			groups, err = otp.DecodeAddresses(row)
			if err != nil {
				return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
			}
			matched, n = matchAddress(groups, otp.HashCodeHMAC(code, secret))
			if n != 1 {
				return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
			}
		}
	}
	return s.finishVerified(ctx, client, requestID, row.Phone, matched.Candidates, previousRefresh)
}

func (s *Services) OTPSelectPatient(ctx context.Context, selectToken string, patientID int64) (handler.Tokens, error) {
	return s.otpSelectPatient(ctx, auth.ClientMobile, selectToken, patientID, "")
}

// WebOTPSelectPatient is OTPSelectPatient for the web cabinet.
func (s *Services) WebOTPSelectPatient(ctx context.Context, selectToken string, patientID int64, previousRefresh string) (handler.Tokens, error) {
	return s.otpSelectPatient(ctx, auth.ClientWeb, selectToken, patientID, previousRefresh)
}

const selectProofTTL = 5 * time.Minute

func (s *Services) otpSelectPatient(ctx context.Context, client auth.Client, selectToken string, patientID int64, previousRefresh string) (handler.Tokens, error) {
	now := time.Now()
	otpRepo := otp.NewRepo(s.SQLite)
	proofHash := otp.HashSelectProof(selectToken)
	row, err := otpRepo.GetBySelectProof(ctx, proofHash)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	if s.staleOTPRow(row) {
		return handler.Tokens{}, errOTPStale()
	}
	if row.UsedAt.Valid {
		return handler.Tokens{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	if !row.SelectProofExpiresAt.Valid || otpTimeExpired(now, row.SelectProofExpiresAt.Time) {
		return handler.Tokens{}, apperr.New(http.StatusUnauthorized, "OTP_EXPIRED", "Код истёк, запросите новый")
	}
	if otpTimeExpired(now, row.ExpiresAt) {
		return handler.Tokens{}, apperr.New(http.StatusUnauthorized, "OTP_EXPIRED", "Код истёк, запросите новый")
	}
	groups, err := otp.DecodeAddresses(row)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	// Locked candidates are the post-delivery set (family expand may widen it).
	// A phone match alone must not admit an id that was excluded or never locked.
	if !addressHasPatient(groups, patientID) {
		return handler.Tokens{}, apperr.New(http.StatusForbidden, "FORBIDDEN", "Forbidden")
	}
	// Frozen scope and recipient must still match live state. A revoke, replacement,
	// or scope flip is reauth; a directory outage is a temporary refusal.
	if err := s.recheckSelectRights(ctx, row); err != nil {
		return handler.Tokens{}, mapOTPLiveErr(err)
	}
	// Fresh MIS membership: phone change, archive, or a deleted card must not keep a stale chooser slot.
	if err := s.assertPatientOnOTPPhone(ctx, row.Phone, patientID); err != nil {
		return handler.Tokens{}, err
	}
	// Allow + TTL + proof hash + candidates_version are enforced inside consumeAndIssue (same TX as Consume).
	// The version is the one read with the proof, so a rewrite after that read cannot be consumed.
	tok, err := s.consumeAndIssue(ctx, client, row.RequestID, patientID, row.Phone, previousRefresh, proofHash, row.CandidatesVersion)
	if err != nil {
		if errors.Is(err, otp.ErrConsumed) {
			return handler.Tokens{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
		}
		var ae *apperr.AppError
		if errors.As(err, &ae) {
			return handler.Tokens{}, ae
		}
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	return tok, nil
}

// assertOTPPhoneAllowed re-checks pilot whitelist at login completion (not only at OTP request).
func (s *Services) assertOTPPhoneAllowed(ctx context.Context, phone string) error {
	return s.assertOTPPhoneAllowedOn(ctx, s.SQLite, phone)
}

// assertOTPPhoneAllowedOn runs the allow check on q so it can share an open SQLite transaction.
func (s *Services) assertOTPPhoneAllowedOn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, phone string) error {
	if !s.Config.Auth.WhitelistRequired() {
		return nil
	}
	allowed := inList(s.Config.Auth.PilotWhitelist, phone)
	if !allowed && s.LKWhitelist != nil {
		type allowOn interface {
			AllowsOn(ctx context.Context, q interface {
				QueryRowContext(context.Context, string, ...any) *sql.Row
			}, envPhones []string, phone string) (bool, error)
		}
		if on, ok := s.LKWhitelist.(allowOn); ok && q != nil {
			ok, err := on.AllowsOn(ctx, q, s.Config.Auth.PilotWhitelist, phone)
			if err != nil {
				s.Logger.Error("lk whitelist lookup failed", "class", "pilot_lk_allow_failed")
				return apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
			}
			allowed = ok
		} else {
			ok, err := s.LKWhitelist.Allows(ctx, s.Config.Auth.PilotWhitelist, phone)
			if err != nil {
				s.Logger.Error("lk whitelist lookup failed", "class", "pilot_lk_allow_failed")
				return apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
			}
			allowed = ok
		}
	}
	if !allowed {
		return apperr.New(http.StatusForbidden, "PILOT_ONLY", "Личный кабинет пока недоступен")
	}
	return nil
}

func (s *Services) Refresh(ctx context.Context, refresh string) (handler.Tokens, error) {
	row, claims, err := s.liveRefresh(ctx, auth.ClientMobile, refresh)
	if err != nil {
		return handler.Tokens{}, err
	}
	_ = auth.NewRefreshStore(s.SQLite).Revoke(ctx, claims.JTI, time.Now())
	tok, err := s.issueTokens(ctx, auth.ClientMobile, row.PatientID, "")
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	return tok, nil
}

const refreshRaceWindow = 10 * time.Second

// WebRefresh rotates a web cabinet refresh token. Absolute session TTL is not extended; idle window resets.
// expectedSession, when set, must match the cookie session or the call returns 409 SESSION_CHANGED.
// A token rotated less than refreshRaceWindow ago yields 409 REFRESH_RACE without killing the sid.
// WebSwitchCard reissues the web session for another card on the same phone.
func (s *Services) WebSwitchCard(ctx context.Context, currentPatientID, targetPatientID int64, refresh string) (handler.Tokens, error) {
	if currentPatientID <= 0 || targetPatientID <= 0 {
		return handler.Tokens{}, apperr.New(http.StatusForbidden, "FORBIDDEN", "Forbidden")
	}
	row, claims, err := s.liveRefresh(ctx, auth.ClientWeb, refresh)
	if err != nil {
		return handler.Tokens{}, err
	}
	if row.PatientID != currentPatientID {
		return handler.Tokens{}, apperr.ErrUnauthorized
	}
	cards, err := s.sessionChooserCards(ctx, currentPatientID, refresh)
	if err != nil {
		var ae *apperr.AppError
		if errors.As(err, &ae) {
			return handler.Tokens{}, ae
		}
		return handler.Tokens{}, apperr.New(http.StatusBadGateway, "INTERNAL", "Не получилось связаться с клиникой, попробуйте ещё раз через минуту")
	}
	if !switchAllowed(cards, targetPatientID) {
		return handler.Tokens{}, apperr.New(http.StatusForbidden, "FORBIDDEN", "Forbidden")
	}
	now := time.Now()
	tx, err := s.SQLite.BeginTx(ctx, nil)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	defer tx.Rollback()
	revoked, err := auth.RevokeOnce(ctx, tx, claims.JTI, now)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	if !revoked {
		return handler.Tokens{}, apperr.ErrUnauthorized
	}
	tok, err := s.issueTokensExec(ctx, tx, auth.ClientWeb, targetPatientID, "", row.Sid, row.SessionExpiresAt)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	if err := tx.Commit(); err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	return tok, nil
}

func (s *Services) WebRefresh(ctx context.Context, refresh, expectedSession string) (handler.Tokens, error) {
	row, claims, err := s.liveRefresh(ctx, auth.ClientWeb, refresh)
	if err != nil {
		return handler.Tokens{}, err
	}
	if expectedSession != "" && expectedSession != row.Sid {
		return handler.Tokens{}, apperr.ErrSessionChanged
	}
	now := time.Now()
	tx, err := s.SQLite.BeginTx(ctx, nil)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	defer tx.Rollback()
	revoked, err := auth.RevokeOnce(ctx, tx, claims.JTI, now)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	if !revoked {
		if s.refreshRace(ctx, tx, claims.JTI, row.Sid, now) {
			_ = tx.Rollback()
			return handler.Tokens{}, apperr.ErrRefreshRace
		}
		_ = auth.RevokeSid(ctx, tx, row.Sid, now)
		_ = tx.Commit()
		return handler.Tokens{}, apperr.ErrUnauthorized
	}
	tok, err := s.issueTokensExec(ctx, tx, auth.ClientWeb, row.PatientID, "", row.Sid, row.SessionExpiresAt)
	if err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	if err := tx.Commit(); err != nil {
		return handler.Tokens{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	return tok, nil
}

// liveRefresh checks a refresh token: signature, stored row, not revoked or expired, same AUTH_MODE and client.
// For web, a token rotated within refreshRaceWindow yields REFRESH_RACE; an older replay kills the sid.
func (s *Services) liveRefresh(ctx context.Context, client auth.Client, refresh string) (auth.RefreshRow, auth.RefreshClaims, error) {
	now := time.Now()
	secret := []byte(s.Config.JWT.Secret)
	if len(secret) == 0 {
		secret = []byte("dev")
	}
	claims, err := auth.ParseRefresh(secret, refresh)
	if err != nil {
		return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrUnauthorized
	}
	store := auth.NewRefreshStore(s.SQLite)
	row, err := store.Get(ctx, claims.JTI)
	if err != nil {
		return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrUnauthorized
	}
	if row.TokenHash != auth.HashToken(refresh) {
		return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrUnauthorized
	}
	if row.Mode != s.Config.Auth.Mode || row.Client != client {
		return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrUnauthorized
	}
	if row.RevokedAt.Valid {
		if client == auth.ClientWeb && s.refreshRace(ctx, s.SQLite, claims.JTI, row.Sid, now) {
			return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrRefreshRace
		}
		if client == auth.ClientWeb && row.Sid != "" {
			_ = auth.RevokeSid(ctx, s.SQLite, row.Sid, now)
		}
		return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrUnauthorized
	}
	if now.After(row.ExpiresAt) {
		return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrUnauthorized
	}
	if client == auth.ClientWeb && !row.SessionExpiresAt.IsZero() && !now.Before(row.SessionExpiresAt) {
		_ = auth.RevokeSid(ctx, s.SQLite, row.Sid, now)
		return auth.RefreshRow{}, auth.RefreshClaims{}, apperr.ErrUnauthorized
	}
	return row, claims, nil
}

func (s *Services) Logout(ctx context.Context, refresh string) error {
	secret := []byte(s.Config.JWT.Secret)
	if len(secret) == 0 {
		secret = []byte("dev")
	}
	claims, err := auth.ParseRefresh(secret, refresh)
	if err != nil {
		return nil
	}
	return auth.NewRefreshStore(s.SQLite).Revoke(ctx, claims.JTI, time.Now())
}

// WebLogout revokes every refresh token for the web session (sid), including tokens issued after this one.
// When expectedSession is set and does not match the cookie session, nothing is revoked and clearCookie is false.
func (s *Services) WebLogout(ctx context.Context, refresh, expectedSession string) (clearCookie bool, err error) {
	if refresh == "" {
		return expectedSession == "", nil
	}
	secret := []byte(s.Config.JWT.Secret)
	if len(secret) == 0 {
		secret = []byte("dev")
	}
	claims, err := auth.ParseRefresh(secret, refresh)
	if err != nil {
		return expectedSession == "", nil
	}
	store := auth.NewRefreshStore(s.SQLite)
	row, err := store.Get(ctx, claims.JTI)
	if err != nil {
		return expectedSession == "", nil
	}
	if row.TokenHash != auth.HashToken(refresh) {
		return expectedSession == "", nil
	}
	if expectedSession != "" && expectedSession != row.Sid {
		return false, nil
	}
	now := time.Now()
	if row.Sid != "" {
		return true, auth.RevokeSid(ctx, s.SQLite, row.Sid, now)
	}
	return true, store.Revoke(ctx, claims.JTI, now)
}

func (s *Services) issueTokens(ctx context.Context, client auth.Client, patientID int64, phone string) (handler.Tokens, error) {
	return s.issueTokensExec(ctx, s.SQLite, client, patientID, phone, "", time.Time{})
}

func (s *Services) issueTokensExec(ctx context.Context, exec auth.Execer, client auth.Client, patientID int64, phone, sid string, sessionExp time.Time) (handler.Tokens, error) {
	now := time.Now()
	secret := []byte(s.Config.JWT.Secret)
	if len(secret) == 0 {
		secret = []byte("dev")
	}
	issuer := s.Config.JWT.Issuer
	accessTTL := time.Duration(s.Config.JWT.AccessTTLMin) * time.Minute
	if accessTTL <= 0 {
		accessTTL = 15 * time.Minute
	}
	refreshTTL := time.Duration(s.Config.JWT.RefreshTTLDays) * 24 * time.Hour
	if refreshTTL <= 0 {
		refreshTTL = 30 * 24 * time.Hour
	}
	if client == auth.ClientWeb {
		abs := s.Config.Auth.WebRefreshTTL
		if abs <= 0 {
			abs = 12 * time.Hour
		}
		idle := s.Config.Auth.WebIdleMin
		if idle <= 0 {
			idle = 20 * time.Minute
		}
		if sid == "" {
			var err error
			sid, err = auth.NewJTI()
			if err != nil {
				return handler.Tokens{}, err
			}
			sessionExp = now.Add(abs)
		}
		if sessionExp.IsZero() {
			sessionExp = now.Add(abs)
		}
		remaining := sessionExp.Sub(now)
		if remaining <= 0 {
			return handler.Tokens{}, apperr.ErrUnauthorized
		}
		// Ц1: web access must not outlive the absolute session.
		if accessTTL > remaining {
			accessTTL = remaining
		}
		idleExp := now.Add(idle)
		if idleExp.After(sessionExp) {
			idleExp = sessionExp
		}
		refreshTTL = idleExp.Sub(now)
		if refreshTTL <= 0 {
			return handler.Tokens{}, apperr.ErrUnauthorized
		}
	}

	mode := s.Config.Auth.Mode
	// Web cabinet returns the access token in the response body; never embed the phone claim.
	if client == auth.ClientWeb {
		phone = ""
	}
	access, err := auth.IssueAccess(secret, issuer, patientID, phone, mode, accessTTL, now)
	if err != nil {
		return handler.Tokens{}, err
	}
	jti, err := auth.NewJTI()
	if err != nil {
		return handler.Tokens{}, err
	}
	refresh, err := auth.IssueRefresh(secret, issuer, patientID, jti, refreshTTL, now)
	if err != nil {
		return handler.Tokens{}, err
	}
	in := auth.RefreshInsert{
		JTI: jti, PatientID: patientID, TokenHash: auth.HashToken(refresh), Mode: mode, Client: client,
		ExpiresAt: now.Add(refreshTTL),
	}
	if client == auth.ClientWeb {
		in.Sid = sid
		in.SessionExpiresAt = sessionExp
	}
	if err := auth.InsertRefresh(ctx, exec, in); err != nil {
		return handler.Tokens{}, err
	}
	tok := handler.Tokens{
		Access:           access,
		Refresh:          refresh,
		AccessExpiresIn:  int(accessTTL.Seconds()),
		RefreshExpiresIn: int(refreshTTL.Seconds()),
	}
	if client == auth.ClientWeb {
		tok.Session = sid
	}
	return tok, nil
}

type otpProfileGroup struct {
	email      string
	candidates []otp.CandidatesItem
}

// groupOTPProfiles buckets adult cards by confirmed mailbox.
// allowRecipientless is true only for opaque pilot delivery without SMTP:
// cards without a deliverable address may form a recipient-less group.
// When SMTP will send real codes, allowRecipientless is false and only
// groups with a non-empty email are kept.
func groupOTPProfiles(pats []repo.OTPPatient, allowRecipientless bool) []*otpProfileGroup {
	var groups []*otpProfileGroup
	byEmail := map[string]*otpProfileGroup{}
	add := func(key, email string, item otp.CandidatesItem) {
		g, ok := byEmail[key]
		if !ok {
			g = &otpProfileGroup{email: email}
			byEmail[key] = g
			groups = append(groups, g)
		}
		g.candidates = append(g.candidates, item)
	}
	for _, p := range pats {
		email := strings.TrimSpace(p.Email)
		if email == "" {
			if allowRecipientless {
				add("", "", otpCandidateFromPatient(p))
			}
			continue
		}
		add(otpAddressKey(email), email, otpCandidateFromPatient(p))
	}
	if allowRecipientless && len(groups) == 0 {
		for _, p := range pats {
			add("", "", otpCandidateFromPatient(p))
		}
	}
	return groups
}

func otpCandidateFromPatient(p repo.OTPPatient) otp.CandidatesItem {
	// Persist only structured name parts needed to rebuild the select label.
	// Do not store a redundant concatenated FullName in SQLite candidates JSON.
	return otp.CandidatesItem{
		PatientID:  p.PatientID,
		LastName:   p.LastName,
		FirstName:  p.FirstName,
		MiddleName: p.MiddleName,
	}
}

func (s *Services) finishVerified(ctx context.Context, client auth.Client, requestID, phone string, cands []otp.CandidatesItem, previousRefresh string) (handler.OTPVerifyResult, error) {
	if len(cands) == 0 {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusNotFound, "PATIENT_NOT_FOUND", "Пациент не найден")
	}
	if err := s.assertOTPPhoneAllowed(ctx, phone); err != nil {
		return handler.OTPVerifyResult{}, err
	}
	// Family scope (one delivered MAX user or mailbox) may widen the web chooser.
	// A change in recipient_count, or a different sole recipient, is reauth for every client.
	// Direct scope (mutual forbid) is never flipped to family. Mobile stays on the confirmed group.
	// Directory or binding outages fail closed: no tokens and no chooser on a stale snapshot.
	check, liveErr := s.loadFamilyExpand(ctx, requestID, phone)
	if err := mapOTPLiveErr(liveErr); err != nil {
		return handler.OTPVerifyResult{}, err
	}
	otpRepo := otp.NewRepo(s.SQLite)
	row, err := otpRepo.Get(ctx, requestID)
	if err != nil {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	version := row.CandidatesVersion
	if client == auth.ClientWeb && check.expand {
		expanded, ver, werr := s.writeFamilyExpansion(ctx, check)
		if werr != nil {
			if errors.Is(werr, errOTPEmptyExpand) {
				return handler.OTPVerifyResult{}, apperr.New(http.StatusNotFound, "PATIENT_NOT_FOUND", "Пациент не найден")
			}
			return handler.OTPVerifyResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		}
		if len(expanded) == 0 {
			return handler.OTPVerifyResult{}, apperr.New(http.StatusNotFound, "PATIENT_NOT_FOUND", "Пациент не найден")
		}
		cands = expanded
		version = ver
	}
	// Mobile keeps one-shot tokens for a single candidate. Web always uses a one-time
	// select_token so verify never Set-Cookie; cookie is issued only from select-patient.
	if len(cands) == 1 && client != auth.ClientWeb {
		if check.expand && !patientStillOnPhone(cands[0].PatientID, check.allPats) {
			return handler.OTPVerifyResult{}, apperr.New(http.StatusNotFound, "PATIENT_NOT_FOUND", "Пациент не найден")
		}
		tok, err := s.consumeAndIssue(ctx, client, requestID, cands[0].PatientID, phone, previousRefresh, "", version)
		if err != nil {
			if errors.Is(err, otp.ErrConsumed) {
				return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
			}
			var ae *apperr.AppError
			if errors.As(err, &ae) {
				return handler.OTPVerifyResult{}, ae
			}
			return handler.OTPVerifyResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		}
		return handler.OTPVerifyResult{
			Access:           tok.Access,
			Refresh:          tok.Refresh,
			AccessExpiresIn:  tok.AccessExpiresIn,
			RefreshExpiresIn: tok.RefreshExpiresIn,
			Session:          tok.Session,
		}, nil
	}
	plain, hash, err := otp.NewSelectProof()
	if err != nil {
		return handler.OTPVerifyResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	now := time.Now()
	exp := now.Add(selectProofTTL)
	if row.ExpiresAt.Before(exp) {
		exp = row.ExpiresAt
	}
	if err := otpRepo.SetSelectProof(ctx, requestID, hash, exp, version); err != nil {
		if errors.Is(err, otp.ErrConsumed) {
			return handler.OTPVerifyResult{}, apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
		}
		return handler.OTPVerifyResult{}, apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
	out := make([]handler.Candidate, 0, len(cands))
	labels := make([]string, 0, len(cands))
	for i, c := range cands {
		label := repo.ProfileSelectLabel(c.LastName, c.FirstName, c.MiddleName)
		if label == "" {
			label = "Профиль " + strconv.Itoa(i+1)
		}
		labels = append(labels, label)
	}
	labels = repo.DisambiguateProfileSelectLabels(labels)
	for i, c := range cands {
		out = append(out, handler.Candidate{
			PatientID: c.PatientID,
			Label:     labels[i],
		})
	}
	return handler.OTPVerifyResult{SelectToken: plain, Candidates: out}, nil
}

var (
	errOTPReauth              = errors.New("otp recipient changed")
	errOTPMaxUnavailable      = errors.New("otp max unavailable")
	errOTPPatientsUnavailable = errors.New("otp patients unavailable")
	errOTPStore               = errors.New("otp store")
	errOTPEmptyExpand         = errors.New("otp expand empty")
)

type familyExpand struct {
	expand   bool
	request  string
	delivery string
	row      otp.RequestRow
	groups   []otp.AddressGroup
	allPats  []repo.OTPPatient
}

// mapOTPLiveErr turns a live recipient/directory failure into a safe client error.
// Reauth is OTP_INVALID. Binding outages use MAX_UNAVAILABLE. MIS read failures use
// the same INTERNAL class as other patient reads. Nothing here is a soft success.
func mapOTPLiveErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errOTPReauth) {
		return apperr.New(http.StatusUnauthorized, "OTP_INVALID", "Неверный код")
	}
	if errors.Is(err, errOTPMaxUnavailable) {
		return apperr.New(http.StatusServiceUnavailable, "MAX_UNAVAILABLE", "MAX временно недоступен. Получите код на e-mail.")
	}
	if errors.Is(err, errOTPPatientsUnavailable) {
		return apperr.New(http.StatusBadGateway, "INTERNAL", "Не получилось связаться с клиникой, попробуйте ещё раз через минуту")
	}
	return apperr.New(http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
}

// recheckSelectRights re-validates the frozen scope and the confirmed recipient before a profile is consumed.
// Family and direct both re-read MIS. A revoked or replaced recipient is reauth even when the count is unchanged.
// Direct never expands.
func (s *Services) recheckSelectRights(ctx context.Context, row otp.RequestRow) error {
	fresh, err := otp.NewRepo(s.SQLite).Get(ctx, row.RequestID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errOTPReauth
		}
		s.Logger.Error("otp request read failed", "class", "otp_store")
		return errOTPStore
	}
	if fresh.AccessScope != row.AccessScope || fresh.RecipientKey != row.RecipientKey || fresh.RecipientCount != row.RecipientCount {
		return errOTPReauth
	}
	_, err = s.loadFamilyExpand(ctx, fresh.RequestID, fresh.Phone)
	return err
}

// loadFamilyExpand re-checks the confirmed recipient for max and email, including direct scope.
// expand is true only for a family lock whose sole recipient is still valid. Direct stays expand=false
// even when one live recipient remains, so mutual forbid cannot become a family chooser.
// Recipient count changes, a missing recipient_key, and ErrNotLinked with a positive count are reauth.
// ErrUnavailable, other binding errors, and OTPPatientsByPhone errors are temporary refusals.
// An empty active phone is not a soft skip: a sole family recipient still expands so the formula can fail closed.
func (s *Services) loadFamilyExpand(ctx context.Context, requestID, phone string) (familyExpand, error) {
	var zero familyExpand
	otpRepo := otp.NewRepo(s.SQLite)
	row, err := otpRepo.Get(ctx, requestID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return zero, errOTPReauth
		}
		s.Logger.Error("otp request read failed", "class", "otp_store")
		return zero, errOTPStore
	}
	delivery := strings.ToLower(strings.TrimSpace(row.IssuedDelivery))
	if delivery != "max" && delivery != "email" {
		return zero, nil
	}
	groups, err := otp.DecodeAddresses(row)
	if err != nil || len(groups) != 1 {
		s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", delivery, "class", "otp_store")
		return zero, errOTPReauth
	}
	allPats, err := s.Repos.Patient.OTPPatientsByPhone(ctx, phone)
	if err != nil {
		s.Logger.Error("otp patients query failed", "class", "patient_read", "channel", delivery)
		return zero, errOTPPatientsUnavailable
	}
	adults := repo.FilterAdultOTPPatients(allPats, time.Now())
	var expand bool
	switch delivery {
	case "max":
		var rerr error
		expand, rerr = s.recheckMaxLockedRecipient(ctx, phone, row, groups[0].Candidates, adults)
		if rerr != nil {
			return zero, rerr
		}
	case "email":
		var rerr error
		expand, rerr = s.recheckEmailLockedRecipient(row, groups[0].Candidates, adults)
		if rerr != nil {
			return zero, rerr
		}
	default:
		return zero, nil
	}
	if row.AccessScope != otp.AccessScopeFamily {
		expand = false
	}
	out := familyExpand{row: row, groups: groups, allPats: allPats}
	if expand {
		out.expand = true
		out.request = requestID
		out.delivery = delivery
	}
	return out, nil
}

// recheckMaxLockedRecipient checks the confirmed MAX user still exists.
// expand is true only when this row is a family lock and exactly one binding remains with that key.
// Otherwise every locked candidate must still sit in that binding's patients ∩ adult phone cards.
func (s *Services) recheckMaxLockedRecipient(ctx context.Context, phone string, row otp.RequestRow, locked []otp.CandidatesItem, adults []repo.OTPPatient) (bool, error) {
	allowed := make([]int64, 0, len(adults))
	for _, p := range adults {
		allowed = append(allowed, p.PatientID)
	}
	bindings, bindErr := s.listMaxOTPBindings(ctx, phone, allowed)
	if bindErr != nil {
		if errors.Is(bindErr, maxbot.ErrNotLinked) {
			if row.RecipientCount > 0 {
				s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", "max")
				return false, errOTPReauth
			}
			return false, nil
		}
		s.Logger.Info("otp.send.audit", "outcome", "unavailable", "channel", "max", "class", "max_unavailable")
		return false, errOTPMaxUnavailable
	}
	if len(bindings) != row.RecipientCount {
		s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", "max")
		return false, errOTPReauth
	}
	matched, ok := maxBindingByKey(bindings, row.RecipientKey)
	if !ok {
		s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", "max")
		return false, errOTPReauth
	}
	soleFamily := row.AccessScope == otp.AccessScopeFamily && len(bindings) == 1
	if soleFamily {
		return true, nil
	}
	if !lockedSubsetOfBinding(locked, matched.PatientIDs, allowed) {
		s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", "max")
		return false, errOTPReauth
	}
	return false, nil
}

// recheckEmailLockedRecipient checks the confirmed mailbox group still exists.
// expand is true only for a family lock with exactly one live mailbox and a matching key.
// Otherwise every locked candidate must still belong to that mailbox group.
func (s *Services) recheckEmailLockedRecipient(row otp.RequestRow, locked []otp.CandidatesItem, adults []repo.OTPPatient) (bool, error) {
	mailGroups := groupOTPProfiles(adults, false)
	if len(mailGroups) != row.RecipientCount {
		s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", "email")
		return false, errOTPReauth
	}
	matched, ok := mailboxGroupByKey(mailGroups, s.otpHMACSecret(), row.RecipientKey)
	if !ok {
		s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", "email")
		return false, errOTPReauth
	}
	soleFamily := row.AccessScope == otp.AccessScopeFamily && len(mailGroups) == 1
	if soleFamily {
		return true, nil
	}
	if !lockedSubsetOfGroup(locked, matched.candidates) {
		s.Logger.Info("otp.send.audit", "outcome", "reauth", "channel", "email")
		return false, errOTPReauth
	}
	return false, nil
}

func maxBindingByKey(bindings []maxbot.OTPBinding, recipientKey string) (maxbot.OTPBinding, bool) {
	if recipientKey == "" {
		return maxbot.OTPBinding{}, false
	}
	for _, b := range bindings {
		if otp.MaxRecipientKey(b.UserID) == recipientKey {
			return b, true
		}
	}
	return maxbot.OTPBinding{}, false
}

func mailboxGroupByKey(groups []*otpProfileGroup, secret, recipientKey string) (*otpProfileGroup, bool) {
	if recipientKey == "" {
		return nil, false
	}
	for _, g := range groups {
		if g == nil {
			continue
		}
		if otp.MailboxRecipientKey(secret, g.email) == recipientKey {
			return g, true
		}
	}
	return nil, false
}

// lockedSubsetOfBinding is true when every locked id is in bindingIDs ∩ adultIDs.
func lockedSubsetOfBinding(locked []otp.CandidatesItem, bindingIDs, adultIDs []int64) bool {
	if len(locked) == 0 {
		return false
	}
	adults := make(map[int64]struct{}, len(adultIDs))
	for _, id := range adultIDs {
		adults[id] = struct{}{}
	}
	allow := make(map[int64]struct{}, len(bindingIDs))
	for _, id := range bindingIDs {
		if _, ok := adults[id]; ok {
			allow[id] = struct{}{}
		}
	}
	for _, c := range locked {
		if _, ok := allow[c.PatientID]; !ok {
			return false
		}
	}
	return true
}

func lockedSubsetOfGroup(locked, group []otp.CandidatesItem) bool {
	if len(locked) == 0 {
		return false
	}
	allow := make(map[int64]struct{}, len(group))
	for _, c := range group {
		allow[c.PatientID] = struct{}{}
	}
	for _, c := range locked {
		if _, ok := allow[c.PatientID]; !ok {
			return false
		}
	}
	return true
}

// confirmedRecipientKey is the opaque id of the group whose code matched.
// MAX falls back to the user id already stored on the group. Email uses the key taken
// from that group's shared mailbox at send (ChartEmail, then MailboxRecipientKey).
// An empty result must not clear a key already on the row.
func confirmedRecipientKey(delivery string, matched otp.AddressGroup) string {
	if matched.RecipientKey != "" {
		return matched.RecipientKey
	}
	if strings.EqualFold(strings.TrimSpace(delivery), otpChannelMax) {
		return otp.MaxRecipientKey(matched.UserID)
	}
	return ""
}

// writeFamilyExpansion sets the web chooser to (baseline ∪ family_on_phone) ∩ active_phone − excluded.
// family_on_phone is the live active phone set for the sole recipient. active_phone already
// excludes archived cards. Baseline ids that left the phone are dropped. An empty result fails closed.
// Excluded adults are never restored. access_scope stays family; the version bump is conditional.
func (s *Services) writeFamilyExpansion(ctx context.Context, check familyExpand) ([]otp.CandidatesItem, int, error) {
	baseline, berr := otp.ParsePatientIDs(check.row.BaselinePatientIDs)
	excluded, eerr := otp.ParsePatientIDs(check.row.ExcludedPatientIDs)
	if berr != nil || eerr != nil || len(check.groups) != 1 {
		s.Logger.Error("otp request expand failed", "class", "otp_store", "channel", check.delivery)
		return nil, 0, errOTPStore
	}
	expanded := buildFamilyExpansion(baseline, excluded, check.allPats, check.groups[0].Candidates)
	if len(expanded) == 0 {
		return nil, check.row.CandidatesVersion, errOTPEmptyExpand
	}
	if sameCandidateSet(expanded, check.groups[0].Candidates) {
		return expanded, check.row.CandidatesVersion, nil
	}
	check.groups[0].Candidates = expanded
	candJSON, merr := json.Marshal(check.groups)
	if merr != nil {
		s.Logger.Error("otp request expand failed", "class", "otp_store", "channel", check.delivery)
		return nil, 0, errOTPStore
	}
	otpRepo := otp.NewRepo(s.SQLite)
	if err := otpRepo.RewriteLockedCandidates(ctx, check.request, string(candJSON), check.row.RecipientKey, check.row.CandidatesVersion); err != nil {
		fresh, gerr := otpRepo.Get(ctx, check.request)
		if gerr != nil || fresh.CandidatesVersion == check.row.CandidatesVersion {
			s.Logger.Error("otp request expand failed", "class", "otp_store", "channel", check.delivery)
			return nil, 0, errOTPStore
		}
		decoded, derr := otp.DecodeAddresses(fresh)
		if derr != nil || len(decoded) != 1 || len(decoded[0].Candidates) == 0 {
			return nil, 0, errOTPStore
		}
		return decoded[0].Candidates, fresh.CandidatesVersion, nil
	}
	return expanded, check.row.CandidatesVersion + 1, nil
}

// buildFamilyExpansion is (baseline ∪ family_on_phone) ∩ active_phone − excluded.
// active is the live phone set (family_on_phone for a sole recipient) and already omits archived cards.
func buildFamilyExpansion(baseline, excluded []int64, active []repo.OTPPatient, locked []otp.CandidatesItem) []otp.CandidatesItem {
	excl := map[int64]struct{}{}
	for _, id := range excluded {
		excl[id] = struct{}{}
	}
	onPhone := map[int64]struct{}{}
	names := map[int64]otp.CandidatesItem{}
	for _, c := range locked {
		names[c.PatientID] = c
	}
	for _, p := range active {
		onPhone[p.PatientID] = struct{}{}
		names[p.PatientID] = otpCandidateFromPatient(p)
	}
	seen := map[int64]struct{}{}
	out := make([]otp.CandidatesItem, 0, len(active))
	add := func(id int64) {
		if _, skip := excl[id]; skip {
			return
		}
		if _, on := onPhone[id]; !on {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		item, ok := names[id]
		if !ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, item)
	}
	for _, id := range baseline {
		add(id)
	}
	for _, p := range active {
		add(p.PatientID)
	}
	return out
}

func sameCandidateSet(a, b []otp.CandidatesItem) bool {
	if len(a) != len(b) {
		return false
	}
	have := map[int64]int{}
	for _, c := range a {
		have[c.PatientID]++
	}
	for _, c := range b {
		n := have[c.PatientID]
		if n == 0 {
			return false
		}
		have[c.PatientID] = n - 1
	}
	for _, n := range have {
		if n != 0 {
			return false
		}
	}
	return true
}

func patientStillOnPhone(patientID int64, pats []repo.OTPPatient) bool {
	for _, p := range pats {
		if p.PatientID == patientID {
			return true
		}
	}
	return false
}

// assertPatientOnOTPPhone confirms the selected card still belongs to the OTP phone in MIS.
func (s *Services) assertPatientOnOTPPhone(ctx context.Context, phone string, patientID int64) error {
	if patientID <= 0 || strings.TrimSpace(phone) == "" {
		return apperr.New(http.StatusForbidden, "FORBIDDEN", "Forbidden")
	}
	pats, err := s.Repos.Patient.OTPPatientsByPhone(ctx, phone)
	if err != nil {
		s.Logger.Error("otp patients query failed", "class", "patient_read", "channel", "select")
		return apperr.New(http.StatusBadGateway, "INTERNAL", "Не получилось связаться с клиникой, попробуйте ещё раз через минуту")
	}
	for _, p := range pats {
		if p.PatientID == patientID {
			return nil
		}
	}
	return apperr.New(http.StatusForbidden, "FORBIDDEN", "Forbidden")
}

func (s *Services) consumeAndIssue(ctx context.Context, client auth.Client, requestID string, patientID int64, phone, previousRefresh, proofHash string, candidatesVersion int) (handler.Tokens, error) {
	conn, err := s.SQLite.Conn(ctx)
	if err != nil {
		return handler.Tokens{}, err
	}
	defer conn.Close()
	// BEGIN IMMEDIATE takes the write lock before we sample "now" for TTL checks.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return handler.Tokens{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	now := time.Now()
	// Re-check pilot allow on the same conn as Consume (avoids SQLite MaxOpenConns=1 deadlock).
	if err := s.assertOTPPhoneAllowedOn(ctx, conn, phone); err != nil {
		return handler.Tokens{}, err
	}
	var chooserIDs []int64
	if client == auth.ClientWeb {
		chooserIDs, err = lockedChooserIDs(ctx, conn, requestID)
		if err != nil {
			return handler.Tokens{}, err
		}
		if len(chooserIDs) == 0 {
			chooserIDs = []int64{patientID}
		}
	}
	if err := otp.NewRepo(s.SQLite).Consume(ctx, conn, requestID, patientID, now, proofHash, candidatesVersion); err != nil {
		return handler.Tokens{}, err
	}
	if client == auth.ClientWeb {
		if err := s.revokeLiveWebCookie(ctx, conn, previousRefresh, now); err != nil {
			return handler.Tokens{}, err
		}
	}
	tok, err := s.issueTokensExec(ctx, conn, client, patientID, phone, "", time.Time{})
	if err != nil {
		return handler.Tokens{}, err
	}
	if client == auth.ClientWeb {
		if err := auth.PutSessionACL(ctx, conn, tok.Session, chooserIDs); err != nil {
			return handler.Tokens{}, err
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return handler.Tokens{}, err
	}
	committed = true
	return tok, nil
}

// refreshRace is true when a revoked token is replayed while another live token still exists for the sid
// and the revocation is younger than refreshRaceWindow (concurrent refresh, not logout).
func (s *Services) refreshRace(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, jti, sid string, now time.Time) bool {
	row, err := auth.GetRefresh(ctx, q, jti)
	if err != nil || !row.RevokedAt.Valid {
		return false
	}
	if now.Sub(row.RevokedAt.Time) >= refreshRaceWindow {
		return false
	}
	live, err := auth.SidHasLive(ctx, q, sid)
	return err == nil && live
}

// revokeLiveWebCookie revokes the whole prior web session carried by previousRefresh.
// The sid is taken from the token row even when that token was already rotated (Щ1).
func (s *Services) revokeLiveWebCookie(ctx context.Context, exec auth.Execer, previousRefresh string, now time.Time) error {
	if previousRefresh == "" {
		return nil
	}
	secret := []byte(s.Config.JWT.Secret)
	if len(secret) == 0 {
		secret = []byte("dev")
	}
	claims, err := auth.ParseRefresh(secret, previousRefresh)
	if err != nil {
		return nil
	}
	q, ok := exec.(interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	})
	if !ok {
		return nil
	}
	row, err := auth.GetRefresh(ctx, q, claims.JTI)
	if err != nil || row.TokenHash != auth.HashToken(previousRefresh) {
		return nil
	}
	if row.Client != auth.ClientWeb || row.Sid == "" {
		return nil
	}
	return auth.RevokeSid(ctx, exec, row.Sid, now)
}

// otpAddressKey keeps the mailbox name as typed: only the domain is case-insensitive.
func otpAddressKey(email string) string {
	i := strings.LastIndex(email, "@")
	if i < 0 {
		return email
	}
	return email[:i+1] + strings.ToLower(email[i+1:])
}

var newOTPCode = otp.RandomCode6

func uniqueOTPCode(taken []string) (string, error) {
	for i := 0; i < 100; i++ {
		c, err := newOTPCode()
		if err != nil {
			return "", err
		}
		if !slices.Contains(taken, c) {
			return c, nil
		}
	}
	return "", errors.New("otp code repeats")
}

const (
	otpSentMessage            = "Если номер зарегистрирован в клинике, код отправлен на e-mail из карточки"
	otpPilotMessage           = "Введите код доступа пилота"
	otpMaxSentMessage         = "Если номер привязан к MAX, код отправлен в мессенджер"
	otpMaxNoDeliveryMessage   = "Код в MAX не отправлен. Получите код на e-mail или привяжите номер в боте."
	otpEmailNoDeliveryMessage = "Код на e-mail не отправлен. Проверьте данные карты или выберите вход через MAX."
	otpDeliveryNone           = "none"
)

func otpDelivery(mode, channel string) string {
	if channel == otpChannelMax {
		return "max"
	}
	if mode == "pilot" {
		return "pilot"
	}
	return "email"
}

// staleOTPRow is true for a row written before per-address codes, in another AUTH_MODE,
// or as an opaque pilot / pre-migration row after SMTP was enabled (must be reissued).
func (s *Services) staleOTPRow(row otp.RequestRow) bool {
	if row.Format != otp.FormatAddresses || row.IssuedMode != s.Config.Auth.Mode {
		return true
	}
	// Empty issued_delivery is the pre-column default: treat like pilot when SMTP is on.
	if s.smtpConfigured() && (row.IssuedDelivery == "pilot" || row.IssuedDelivery == "") {
		return true
	}
	return false
}

// otpTimeExpired is true at the exact expiry instant (now >= exp), not only strictly after.
func otpTimeExpired(now, exp time.Time) bool {
	return !now.Before(exp)
}

func errOTPStale() error {
	return apperr.New(http.StatusUnauthorized, "OTP_EXPIRED", "Код устарел, запросите новый")
}

// matchAddress returns the mailbox whose code matched and how many matched; only one match may be used.
func matchAddress(groups []otp.AddressGroup, hash string) (otp.AddressGroup, int) {
	var found otp.AddressGroup
	n := 0
	for _, g := range groups {
		if len(g.CodeHash) == len(hash) && subtle.ConstantTimeCompare([]byte(g.CodeHash), []byte(hash)) == 1 {
			found = g
			n++
		}
	}
	return found, n
}

func addressHasPatient(groups []otp.AddressGroup, patientID int64) bool {
	for _, g := range groups {
		for _, c := range g.Candidates {
			if c.PatientID == patientID {
				return true
			}
		}
	}
	return false
}

// deliverOTPMail queues the letters and waits until the worker accepts at least one.
// A queue rejection or a send that delivers nothing is an error the caller can show;
// the worker already removes the code when nothing was delivered.
func (s *Services) deliverOTPMail(ctx context.Context, job otpMailJob) error {
	job.result = make(chan int, 1)
	if err := s.enqueueOTPMail(job); err != nil {
		s.cleanupEmailDelivery(ctx, job.requestID, job.reservationID)
		s.Logger.Info("otp.send.audit", "channel", otpChannelEmail, "outcome", "queue_failed", "request_id", job.requestID)
		return apperr.New(http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE", "Не получилось отправить код на e-mail. Попробуйте позже или выберите вход через MAX.")
	}
	select {
	case n := <-job.result:
		if n > 0 {
			return nil
		}
	case <-ctx.Done():
	}
	s.Logger.Info("otp.send.audit", "channel", otpChannelEmail, "outcome", "not_delivered", "request_id", job.requestID)
	return apperr.New(http.StatusServiceUnavailable, "EMAIL_UNAVAILABLE", "Не получилось отправить код на e-mail. Попробуйте позже или выберите вход через MAX.")
}

func codeHashes(groups []otp.AddressGroup) []string {
	out := make([]string, len(groups))
	for i, g := range groups {
		out[i] = g.CodeHash
	}
	return out
}

var sendOTPMail = func(ctx context.Context, s *Services, email, code string) error {
	// DevChannel logs the OTP — never attach it in pilot/prod.
	if s.Config.Auth.Mode == "dev" {
		return otp.DevChannel{Logger: s.Logger}.Send(ctx, otp.Patient{MaskedEmail: otp.MaskEmail(email)}, code)
	}
	return otp.NewEmailChannel(s.Config.SMTP).Send(ctx, otp.Patient{Email: email, MaskedEmail: otp.MaskEmail(email)}, code)
}

func inList(list []string, phone string) bool {
	for _, v := range list {
		if strings.TrimSpace(v) == phone {
			return true
		}
	}
	return false
}

func normalizePhone(phone string) string {
	return repo.NormalizePhone(phone)
}

func normalizeIP(remoteAddr string) string {
	remoteAddr = strings.TrimSpace(remoteAddr)
	if remoteAddr == "" {
		return "unknown"
	}
	// X-Forwarded-For can have list
	if strings.Contains(remoteAddr, ",") {
		remoteAddr = strings.TrimSpace(strings.Split(remoteAddr, ",")[0])
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil && host != "" {
		return host
	}
	return remoteAddr
}
