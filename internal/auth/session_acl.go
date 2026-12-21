package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// PutSessionACL stores the chooser patient ids granted to a web session.
func PutSessionACL(ctx context.Context, exec Execer, sid string, ids []int64) error {
	if sid == "" {
		return fmt.Errorf("session acl: empty sid")
	}
	if ids == nil {
		ids = []int64{}
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return fmt.Errorf("session acl: %w", err)
	}
	_, err = exec.ExecContext(ctx, `
INSERT INTO web_session_acl(sid, patient_ids) VALUES(@sid, @ids)
ON CONFLICT(sid) DO UPDATE SET patient_ids=excluded.patient_ids`,
		sql.Named("sid", sid),
		sql.Named("ids", string(raw)),
	)
	if err != nil {
		return fmt.Errorf("session acl put: %w", err)
	}
	return nil
}

// GetSessionACL returns the chooser ids for sid. Missing rows yield an empty list.
func GetSessionACL(ctx context.Context, q rowQuerier, sid string) ([]int64, error) {
	if sid == "" {
		return nil, nil
	}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT patient_ids FROM web_session_acl WHERE sid=@sid`, sql.Named("sid", sid)).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, err
	}
	return ids, nil
}
