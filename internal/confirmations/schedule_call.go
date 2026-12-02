package confirmations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ScheduleCallMark is a registry call overlay stored in SQLite.
// It is never written into appointment_confirmations.
type ScheduleCallMark struct {
	PlanningID    int64
	Mark          string
	NoteCode      string
	UpdatedBy     string
	StaffID       int64
	UpdatedByName string
	UpdatedAt     string
	Version       int
}

func (m ScheduleCallMark) AuthorDisplay() string {
	return displayAuthor(m.UpdatedBy, m.UpdatedByName)
}

var (
	ErrUnknownCallMark = errors.New("UNKNOWN_CALL_MARK")
	ErrCallMarkChanged = errors.New("CALL_MARK_CHANGED")
)

// MapByPlanningIDs loads call marks for the given planning ids.
func (r *Repo) MapByPlanningIDs(ctx context.Context, planningIDs []int64) (map[int64]ScheduleCallMark, error) {
	out := map[int64]ScheduleCallMark{}
	if len(planningIDs) == 0 {
		return out, nil
	}
	q := `
SELECT planning_id, mark, IFNULL(note_code,''), IFNULL(updated_by,''), IFNULL(staff_id,0), IFNULL(updated_by_name,''), updated_at, IFNULL(version,1)
FROM schedule_call_marks WHERE planning_id IN (` + placeholders(len(planningIDs)) + `)`
	args := make([]any, len(planningIDs))
	for i, id := range planningIDs {
		args[i] = id
	}
	rs, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("schedule call marks: %w", err)
	}
	defer rs.Close()
	for rs.Next() {
		row, err := scanScheduleCallMark(rs)
		if err != nil {
			return nil, err
		}
		out[row.PlanningID] = row
	}
	return out, rs.Err()
}

// ApplyScheduleCallMark stores a versioned registry mark and an audit row.
// A missing row is version 0. The first saved mark becomes version 1.
func (r *Repo) ApplyScheduleCallMark(ctx context.Context, planningID int64, version int, mark, noteCode string, author Author, now time.Time, guard SQLGuard) (ScheduleCallMark, error) {
	if planningID <= 0 {
		return ScheduleCallMark{}, ErrAppointmentNotFound
	}
	mark, err := normalizeCallMark(mark)
	if err != nil {
		return ScheduleCallMark{}, err
	}
	noteCode, err = normalizeNoteCode(noteCode)
	if err != nil {
		return ScheduleCallMark{}, err
	}
	if version < 0 {
		return ScheduleCallMark{}, ErrCallMarkChanged
	}
	updated := FormatWaitlistUTC(now)
	var out ScheduleCallMark
	err = r.withImmediate(ctx, ctx, guard, func(conn *sql.Conn) error {
		var applyErr error
		out, applyErr = applyScheduleCallMarkConn(ctx, conn, planningID, version, mark, noteCode, updated, author)
		return applyErr
	})
	if err != nil && out.PlanningID == 0 {
		return ScheduleCallMark{}, err
	}
	return out, err
}

func applyScheduleCallMarkConn(ctx context.Context, conn *sql.Conn, planningID int64, version int, mark, noteCode, updated string, author Author) (ScheduleCallMark, error) {
	current, ok, err := scanScheduleCallMarkByID(ctx, conn, planningID)
	if err != nil {
		return ScheduleCallMark{}, err
	}
	if !ok {
		if version != 0 {
			return ScheduleCallMark{PlanningID: planningID, Version: 0}, ErrCallMarkChanged
		}
		if mark == "" && noteCode == "" {
			return ScheduleCallMark{PlanningID: planningID, Version: 0}, nil
		}
		_, err = conn.ExecContext(ctx, `
INSERT INTO schedule_call_marks (planning_id, mark, note_code, updated_by, staff_id, updated_by_name, updated_at, version)
VALUES (?, ?, ?, ?, ?, ?, ?, 1)`,
			planningID, mark, noteCode, author.Login, nullStaffID(author.ID), nullName(author.Name), updated)
		if err != nil {
			if callMarkConstraint(err) {
				fresh, found, _ := scanScheduleCallMarkByID(ctx, conn, planningID)
				if !found {
					fresh = ScheduleCallMark{PlanningID: planningID, Version: 0}
				}
				return fresh, ErrCallMarkChanged
			}
			return ScheduleCallMark{}, fmt.Errorf("insert schedule call mark: %w", err)
		}
		if err := insertScheduleCallMarkLog(ctx, conn, planningID, mark, noteCode, updated, author); err != nil {
			return ScheduleCallMark{}, err
		}
		return scanScheduleCallMarkFound(ctx, conn, planningID)
	}
	if current.Version != version {
		return current, ErrCallMarkChanged
	}
	res, err := conn.ExecContext(ctx, `
UPDATE schedule_call_marks
SET mark = ?, note_code = ?, updated_by = ?, staff_id = ?, updated_by_name = ?, updated_at = ?, version = version + 1
WHERE planning_id = ? AND version = ?`,
		mark, noteCode, author.Login, nullStaffID(author.ID), nullName(author.Name), updated, planningID, version)
	if err != nil {
		return ScheduleCallMark{}, fmt.Errorf("update schedule call mark: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ScheduleCallMark{}, err
	}
	if n == 0 {
		fresh, found, _ := scanScheduleCallMarkByID(ctx, conn, planningID)
		if !found {
			fresh = ScheduleCallMark{PlanningID: planningID, Version: 0}
		}
		return fresh, ErrCallMarkChanged
	}
	if err := insertScheduleCallMarkLog(ctx, conn, planningID, mark, noteCode, updated, author); err != nil {
		return ScheduleCallMark{}, err
	}
	return scanScheduleCallMarkFound(ctx, conn, planningID)
}

func insertScheduleCallMarkLog(ctx context.Context, conn *sql.Conn, planningID int64, mark, noteCode, created string, author Author) error {
	_, err := conn.ExecContext(ctx, `
INSERT INTO schedule_call_mark_log (planning_id, mark, note_code, staff_id, staff_login, staff_name, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		planningID, mark, noteCode, nullStaffID(author.ID), author.Login, nullName(author.Name), created)
	if err != nil {
		return fmt.Errorf("insert schedule call mark log: %w", err)
	}
	return nil
}

func scanScheduleCallMarkFound(ctx context.Context, conn *sql.Conn, planningID int64) (ScheduleCallMark, error) {
	row, _, err := scanScheduleCallMarkByID(ctx, conn, planningID)
	return row, err
}

type callMarkScanner interface {
	Scan(dest ...any) error
}

func scanScheduleCallMark(s callMarkScanner) (ScheduleCallMark, error) {
	var row ScheduleCallMark
	err := s.Scan(&row.PlanningID, &row.Mark, &row.NoteCode, &row.UpdatedBy, &row.StaffID, &row.UpdatedByName, &row.UpdatedAt, &row.Version)
	return row, err
}

func scanScheduleCallMarkByID(ctx context.Context, q rowQuery, planningID int64) (ScheduleCallMark, bool, error) {
	row, err := scanScheduleCallMark(q.QueryRowContext(ctx, `
SELECT planning_id, mark, IFNULL(note_code,''), IFNULL(updated_by,''), IFNULL(staff_id,0), IFNULL(updated_by_name,''), updated_at, IFNULL(version,1)
FROM schedule_call_marks WHERE planning_id = ?`, planningID))
	if err == sql.ErrNoRows {
		return ScheduleCallMark{}, false, nil
	}
	if err != nil {
		return ScheduleCallMark{}, false, err
	}
	return row, true, nil
}

func normalizeCallMark(mark string) (string, error) {
	mark = strings.ToLower(strings.TrimSpace(mark))
	switch mark {
	case "", "reached", "no_answer", "callback":
		return mark, nil
	default:
		return "", ErrUnknownCallMark
	}
}

func normalizeNoteCode(code string) (string, error) {
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return "", nil
	}
	if len(code) > 32 {
		return "", ErrUnknownCallMark
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return "", ErrUnknownCallMark
		}
	}
	return code, nil
}

func callMarkConstraint(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "constraint") || strings.Contains(msg, "unique")
}
