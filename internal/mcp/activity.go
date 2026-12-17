package mcp

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/divyam234/codeforge/internal/storage"
	"github.com/panyam/mcpkit/core"
	kit "github.com/panyam/mcpkit/server"
)

type dashboardContextKey struct{}

// DashboardContext marks internal, authenticated dashboard calls. The marker
// is not taken from caller-provided JSON or HTTP headers.
func DashboardContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, dashboardContextKey{}, true)
}

func (s *Server) SetActivityStore(store *storage.Store) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activity = store
}

func (s *Server) DashboardTools() []*core.ToolDef {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*core.ToolDef, 0, len(s.tools))
	for _, t := range s.tools {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) recordActivity(ctx context.Context, req *core.Request, next kit.MiddlewareFunc) (response *core.Response, err error) {
	s.mu.RLock()
	store := s.activity
	s.mu.RUnlock()
	if store == nil || req.Method != "tools/call" {
		return next(ctx, req)
	}
	var p struct {
		Name      string                     `json:"name"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	}
	raw := req.Params.Raw()
	if json.Unmarshal(raw, &p) != nil {
		return next(ctx, req)
	}
	if len(p.Name) > 128 {
		p.Name = p.Name[:128]
	}
	var cwd, action string
	_ = json.Unmarshal(p.Arguments["cwd"], &cwd)
	_ = json.Unmarshal(p.Arguments["action"], &action)
	if action == "" {
		_ = json.Unmarshal(p.Arguments["op"], &action)
	}
	if cwd == "" {
		cwd = "."
	}
	if len(cwd) > 1024 {
		cwd = cwd[:1024]
	}
	if len(action) > 64 {
		action = ""
	}
	keys := make([]string, 0, len(p.Arguments))
	for k := range p.Arguments {
		if len(k) <= 80 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	session, client := "uncorrelated", "Uncorrelated MCP"
	if ctx.Value(dashboardContextKey{}) == true {
		session = "dashboard"
		client = "Dashboard"
	}
	start := time.Now()
	id, beginErr := store.BeginActivity(ctx, storage.Activity{Session: session, Client: client, Tool: p.Name, CWD: cwd, Action: action, ArgumentKeys: strings.Join(keys, ", "), StartedAt: start.UnixMilli(), InputBytes: len(raw)})
	if beginErr != nil {
		s.logger.Warn("activity recording failed", "error", beginErr)
		return next(ctx, req)
	}
	capture, _ := store.PayloadCapture(ctx)
	if capture {
		args, _ := json.Marshal(p.Arguments)
		if e := store.RecordPayload(ctx, id, storage.PayloadPreview(args), ""); e != nil {
			s.logger.Warn("payload capture failed", "error", e)
		}
	}
	defer func() {
		status := "error"
		size := 0
		jobID := ""
		var preview string
		if err == nil && response != nil && response.Error == nil {
			data, e := json.Marshal(response.Result)
			if e == nil {
				size = len(data)
				if capture {
					preview = storage.PayloadPreview(data)
				}
				var envelope struct {
					IsError           bool `json:"isError"`
					StructuredContent struct {
						Result struct {
							SessionID string `json:"session_id"`
							Started   *struct {
								SessionID string `json:"session_id"`
							} `json:"started"`
						} `json:"result"`
					} `json:"structuredContent"`
				}
				if json.Unmarshal(data, &envelope) == nil && !envelope.IsError {
					status = "ok"
				}
				jobID = envelope.StructuredContent.Result.SessionID
				if envelope.StructuredContent.Result.Started != nil {
					jobID = envelope.StructuredContent.Result.Started.SessionID
				}
			}
		}
		saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if capture && preview != "" {
			if e := store.RecordPayload(saveCtx, id, "", preview); e != nil {
				s.logger.Warn("payload capture failed", "error", e)
			}
		}
		if e := store.FinishActivity(saveCtx, id, status, time.Since(start).Milliseconds(), size, jobID); e != nil {
			s.logger.Warn("activity completion recording failed", "error", e)
		}
	}()
	return next(ctx, req)
}
