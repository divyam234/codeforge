package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/panyam/mcpkit/experimental/ext/events"
)

// WebhookStore keeps subscription identity, verification and delivery status
// in the existing private CodeForge state database.
type WebhookStore struct{ db *sql.DB }

func (s *Store) Webhooks(ctx context.Context) (*WebhookStore, error) {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS event_webhooks (
		canonical_key BLOB PRIMARY KEY, target BLOB NOT NULL
	)`); err != nil {
		return nil, err
	}
	return &WebhookStore{db: s.db}, nil
}

func (s *WebhookStore) GetWebhook(ctx context.Context, req events.GetWebhookRequest) (events.GetWebhookResponse, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT target FROM event_webhooks WHERE canonical_key = ?", req.CanonicalKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return events.GetWebhookResponse{}, nil
	}
	if err != nil {
		return events.GetWebhookResponse{}, err
	}
	var target events.WebhookTarget
	if err := json.Unmarshal(raw, &target); err != nil {
		return events.GetWebhookResponse{}, err
	}
	return events.GetWebhookResponse{Target: target, Found: true}, nil
}

func (s *WebhookStore) SaveWebhook(ctx context.Context, req events.SaveWebhookRequest) (events.SaveWebhookResponse, error) {
	raw, err := json.Marshal(req.Target)
	if err != nil {
		return events.SaveWebhookResponse{}, err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO event_webhooks(canonical_key,target) VALUES (?,?) ON CONFLICT(canonical_key) DO UPDATE SET target=excluded.target", req.Target.CanonicalKey, raw)
	return events.SaveWebhookResponse{}, err
}

func (s *WebhookStore) DeleteWebhook(ctx context.Context, req events.DeleteWebhookRequest) (events.DeleteWebhookResponse, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, "DELETE FROM event_webhooks WHERE canonical_key = ? RETURNING target", req.CanonicalKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return events.DeleteWebhookResponse{}, nil
	}
	if err != nil {
		return events.DeleteWebhookResponse{}, err
	}
	var target events.WebhookTarget
	if err := json.Unmarshal(raw, &target); err != nil {
		return events.DeleteWebhookResponse{}, err
	}
	return events.DeleteWebhookResponse{Removed: target, Found: true}, nil
}

func (s *WebhookStore) ListWebhooks(ctx context.Context, _ events.ListWebhooksRequest) (events.ListWebhooksResponse, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT target FROM event_webhooks")
	if err != nil {
		return events.ListWebhooksResponse{}, err
	}
	defer rows.Close()
	var out events.ListWebhooksResponse
	for rows.Next() {
		var raw []byte
		var target events.WebhookTarget
		if err := rows.Scan(&raw); err != nil {
			return out, err
		}
		if err := json.Unmarshal(raw, &target); err != nil {
			return out, err
		}
		out.Targets = append(out.Targets, target)
	}
	return out, rows.Err()
}

func (s *WebhookStore) CountWebhooks(ctx context.Context, _ events.CountWebhooksRequest) (events.CountWebhooksResponse, error) {
	var out events.CountWebhooksResponse
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM event_webhooks").Scan(&out.Count)
	return out, err
}

var _ events.WebhookStore = (*WebhookStore)(nil)
