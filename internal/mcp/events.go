package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/divyam234/codeforge/internal/process"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/panyam/mcpkit/core"
	"github.com/panyam/mcpkit/experimental/ext/events"
)

const JobFinishedEvent = "job.finished"

// RegisterJobEvents enables standard MCP job completion subscriptions.
// Only authenticated callers can create webhook subscriptions.
func (s *Server) RegisterJobEvents(root string, store events.WebhookStore) error {
	if store == nil {
		return errors.New("persistent webhook store is required")
	}
	return s.registerJobEvents(root, events.NewWebhookRegistry(events.WithWebhookStore(store)))
}

func (s *Server) registerJobEvents(root string, webhooks *events.WebhookRegistry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.registrationClosed || s.jobYield != nil {
		return errors.New("job events must be registered once before serving")
	}
	schema, err := jsonschema.For[process.JobCompletion](nil)
	if err != nil {
		return err
	}
	normalize := func(path string) (string, bool) {
		if strings.TrimSpace(path) == "" {
			return "", false
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		rel, err := filepath.Rel(root, filepath.Clean(path))
		return filepath.ToSlash(rel), err == nil && filepath.IsLocal(rel)
	}
	def := events.EventDef{
		Name:        JobFinishedEvent,
		Description: "A retained CodeForge job reached a terminal state. Use job_status with the session_id to inspect its output.",
		Delivery:    []string{"webhook"},
		InputSchema: map[string]any{
			"type": "object", "required": []string{"cwd"}, "additionalProperties": false,
			"properties": map[string]any{
				"cwd":        map[string]any{"type": "string", "minLength": 1, "description": "Exact workspace directory, relative to the CodeForge root or an absolute path inside it."},
				"session_id": map[string]any{"type": "string", "minLength": 1, "description": "Optional exact retained job ID."},
				"name":       map[string]any{"type": "string", "minLength": 1, "description": "Optional stable job name."},
			},
		},
		PayloadSchema: schema,
		OnSubscribe: func(_ events.HookContext, args map[string]any) error {
			cwd, _ := args["cwd"].(string)
			if _, ok := normalize(cwd); !ok {
				return events.ErrSubscribeForbidden
			}
			return nil
		},
		Match: func(h events.HookContext, event events.Event, args map[string]any) bool {
			owner, _ := event.Meta["codeforge/owner"].(string)
			if owner == "" || owner != h.Principal() {
				return false
			}
			var job process.JobCompletion
			if json.Unmarshal(event.Data, &job) != nil {
				return false
			}
			cwd, _ := args["cwd"].(string)
			rel, ok := normalize(cwd)
			if !ok || rel != job.CWD {
				return false
			}
			if id, ok := args["session_id"].(string); ok && id != job.SessionID {
				return false
			}
			if name, ok := args["name"].(string); ok && name != job.Name {
				return false
			}
			return true
		},
		Transform: func(_ events.HookContext, event events.Event, _ map[string]any) (events.Event, bool) {
			// Internal identity is only used for matching; never send it.
			event.Meta = nil
			return event, true
		},
	}
	source, yield := events.NewYieldingSource[process.JobCompletion](def, events.WithoutCursors())
	source.SetMetaFunc(func(ctx context.Context, _ process.JobCompletion) map[string]any {
		owner, _ := ctx.Value(jobOwnerKey{}).(string)
		return map[string]any{"codeforge/owner": owner}
	})
	events.Register(events.Config{
		Server: s.sdk, Sources: []events.EventSource{source},
		Webhooks: webhooks,
	})
	s.jobYield = yield
	return nil
}

type jobOwnerKey struct{}

// JobCompletionCallback captures only the authenticated principal, not the
// originating HTTP request or its cancellation context.
func (s *Server) JobCompletionCallback(ctx context.Context) func(process.JobCompletion) {
	if s == nil {
		return nil
	}
	owner := core.PrincipalFor(core.AuthClaims(ctx))
	s.mu.RLock()
	yield, store := s.jobYield, s.activity
	s.mu.RUnlock()
	if (yield == nil || owner == "") && store == nil {
		return nil
	}
	return func(job process.JobCompletion) {
		if store != nil {
			saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if err := store.SaveJobCompletion(saveCtx, job); err != nil {
				s.logger.Warn("job history recording failed", "error", err)
			}
			cancel()
		}
		if yield != nil && owner != "" {
			if err := yield(context.WithValue(context.Background(), jobOwnerKey{}, owner), job); err != nil {
				s.logger.Warn("job event publication failed", "session_id", job.SessionID, "error", err)
			}
		}
	}
}
