package service

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/apperr"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/auth"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/handler"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/otp"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func lockedChooserIDs(ctx context.Context, q rowQuery, requestID string) ([]int64, error) {
	var cand string
	var format int
	err := q.QueryRowContext(ctx, `
SELECT candidates, format FROM otp_requests WHERE request_id=@rid`,
		sql.Named("rid", requestID),
	).Scan(&cand, &format)
	if err != nil {
		return nil, err
	}
	groups, err := otp.DecodeAddresses(otp.RequestRow{CandidatesJSON: cand, Format: format})
	if err != nil {
		return nil, err
	}
	seen := map[int64]struct{}{}
	ids := make([]int64, 0)
	for _, g := range groups {
		for _, c := range g.Candidates {
			if c.PatientID <= 0 {
				continue
			}
			if _, ok := seen[c.PatientID]; ok {
				continue
			}
			seen[c.PatientID] = struct{}{}
			ids = append(ids, c.PatientID)
		}
	}
	return ids, nil
}

func (s *Services) sessionChooserCards(ctx context.Context, currentPatientID int64, refresh string) ([]repo.OTPPatient, error) {
	row, _, err := s.liveRefresh(ctx, auth.ClientWeb, refresh)
	if err != nil {
		return nil, err
	}
	if row.PatientID != currentPatientID {
		return nil, apperr.ErrUnauthorized
	}
	allowed, err := auth.GetSessionACL(ctx, s.SQLite, row.Sid)
	if err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		allowed = []int64{currentPatientID}
	}
	live, err := s.linkedCards(ctx, currentPatientID)
	if err != nil {
		return nil, err
	}
	allow := map[int64]struct{}{}
	for _, id := range allowed {
		allow[id] = struct{}{}
	}
	out := make([]repo.OTPPatient, 0, len(allowed))
	seen := map[int64]struct{}{}
	for _, p := range live {
		if _, ok := allow[p.PatientID]; !ok {
			continue
		}
		if _, dup := seen[p.PatientID]; dup {
			continue
		}
		seen[p.PatientID] = struct{}{}
		out = append(out, p)
	}
	if _, ok := seen[currentPatientID]; !ok {
		out = append([]repo.OTPPatient{{PatientID: currentPatientID}}, out...)
	}
	return out, nil
}

func cardsFromPatients(pats []repo.OTPPatient) []handler.Candidate {
	labels := make([]string, 0, len(pats))
	for i, c := range pats {
		label := repo.ProfileSelectLabel(c.LastName, c.FirstName, c.MiddleName)
		if label == "" {
			label = "Профиль " + strconv.Itoa(i+1)
		}
		labels = append(labels, label)
	}
	labels = repo.DisambiguateProfileSelectLabels(labels)
	out := make([]handler.Candidate, 0, len(pats))
	for i, c := range pats {
		out = append(out, handler.Candidate{PatientID: c.PatientID, Label: labels[i]})
	}
	return out
}

// WebLinkedCards lists only the cards granted to this web session chooser.
func (s *Services) WebLinkedCards(ctx context.Context, currentPatientID int64, refresh string) ([]handler.Candidate, error) {
	pats, err := s.sessionChooserCards(ctx, currentPatientID, refresh)
	if err != nil {
		return nil, err
	}
	return cardsFromPatients(pats), nil
}

func switchAllowed(cards []repo.OTPPatient, target int64) bool {
	for _, c := range cards {
		if c.PatientID == target {
			return true
		}
	}
	return false
}
