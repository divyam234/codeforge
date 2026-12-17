package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const payloadSchema = `CREATE TABLE IF NOT EXISTS dashboard_payloads (
	activity_id INTEGER PRIMARY KEY REFERENCES dashboard_activity(id) ON DELETE CASCADE,
	arguments TEXT NOT NULL DEFAULT '', response TEXT NOT NULL DEFAULT '')`

type CallPayload struct {
	Arguments string `json:"arguments"`
	Response  string `json:"response"`
}

func (s *Store) PayloadCapture(ctx context.Context) (bool, error) {
	v, _, err := s.GetMeta(ctx, "dashboard_capture_payloads")
	return v == "true", err
}
func (s *Store) SetPayloadCapture(ctx context.Context, on bool) error {
	v := "false"
	if on {
		v = "true"
	}
	return s.SetMeta(ctx, "dashboard_capture_payloads", v)
}
func (s *Store) ClearPayloads(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO meta(key,value) VALUES('dashboard_capture_payloads','false') ON CONFLICT(key) DO UPDATE SET value='false'"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM dashboard_payloads"); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) RecordPayload(ctx context.Context, id int64, arguments, response string) error {
	// Check the preference in the same statement so switching capture off
	// prevents subsequent writes by already-running requests.
	_, err := s.db.ExecContext(ctx, `INSERT INTO dashboard_payloads(activity_id,arguments,response)
	SELECT ?,?,? WHERE EXISTS(SELECT 1 FROM meta WHERE key='dashboard_capture_payloads' AND value='true')
	ON CONFLICT(activity_id) DO UPDATE SET arguments=CASE WHEN excluded.arguments='' THEN arguments ELSE excluded.arguments END,response=excluded.response`, id, arguments, response)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM dashboard_payloads WHERE activity_id NOT IN (SELECT activity_id FROM dashboard_payloads ORDER BY activity_id DESC LIMIT 500)`)
	return err
}
func (s *Store) Payload(ctx context.Context, id int64) (CallPayload, bool, error) {
	var p CallPayload
	err := s.db.QueryRowContext(ctx, "SELECT arguments,response FROM dashboard_payloads WHERE activity_id=?", id).Scan(&p.Arguments, &p.Response)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

// Payload previews are explicitly opt-in. Key-based redaction is a
// defense-in-depth measure, not a guarantee that source/log strings are safe.
func PayloadPreview(raw []byte) string {
	if len(raw) > 64*1024 {
		return "[Payload exceeds 64 KiB capture limit]"
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "[Invalid JSON omitted]"
	}
	var redact func(any)
	redact = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			for k, value := range x {
				key := strings.ToLower(strings.NewReplacer("-", "_", " ", "_").Replace(k))
				if strings.Contains(key, "password") || strings.Contains(key, "secret") || strings.Contains(key, "token") || strings.Contains(key, "api_key") || strings.Contains(key, "private_key") || strings.Contains(key, "credential") || key == "pair_code" || key == "ticket" || key == "authorization" || key == "cookie" || key == "environment" || key == "input" || key == "_meta" || key == "blob" || key == "data" {
					x[k] = "[redacted]"
					continue
				}
				redact(value)
			}
		case []any:
			for _, value := range x {
				redact(value)
			}
		}
	}
	redact(v)
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "[Payload unavailable]"
	}
	if len(data) > 64*1024 {
		return "[Formatted payload exceeds 64 KiB capture limit]"
	}
	return string(data)
}
