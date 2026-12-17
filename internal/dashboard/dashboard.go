package dashboard

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/divyam234/codeforge/internal/mcp"
	"github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/storage"
	"github.com/panyam/mcpkit/experimental/ext/events"
)

//go:embed dist
var assets embed.FS

type Config struct {
	Password, PublicURL, Root, Version string
	Store                              *storage.Store
	Processes                          *process.Manager
	MCP                                *mcp.Server
	Webhooks                           events.WebhookStore
	ToolHandler                        http.Handler
	APIKey                             string
}

type Dashboard struct {
	cfg         Config
	files       http.Handler
	mu          sync.Mutex
	sessions    map[string]time.Time
	failures    int
	lastFailure time.Time
	started     time.Time
}

func New(cfg Config) *Dashboard {
	sub, err := fs.Sub(assets, "dist")
	if err != nil {
		panic(err)
	}
	return &Dashboard{cfg: cfg, files: http.StripPrefix("/dashboard/", http.FileServer(http.FS(sub))), sessions: map[string]time.Time{}, started: time.Now()}
}
func (d *Dashboard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dashboard" {
			http.Redirect(w, r, "/dashboard/", http.StatusSeeOther)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/dashboard/") {
			d.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (d *Dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	if d.cfg.Password == "" {
		http.Error(w, "Dashboard disabled: configure CODEFORGE_API_KEY.", http.StatusServiceUnavailable)
		return
	}
	if !d.secure(r) {
		http.Error(w, "Dashboard requires HTTPS or loopback access.", http.StatusForbidden)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/dashboard/")
	if !strings.HasPrefix(path, "api/") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", 405)
			return
		}
		d.files.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodGet {
		if r.Method != http.MethodPost || r.Header.Get("X-CodeForge-Dashboard") != "1" || !d.sameOrigin(r) || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			fail(w, 403, "Request rejected by dashboard CSRF policy")
			return
		}
	}
	if path == "api/login" && r.Method == http.MethodPost {
		d.login(w, r)
		return
	}
	if !d.authorized(r) {
		fail(w, 401, "Sign in to CodeForge")
		return
	}
	switch {
	case path == "api/logout" && r.Method == http.MethodPost:
		c, _ := r.Cookie("codeforge_dashboard")
		d.mu.Lock()
		delete(d.sessions, c.Value)
		d.mu.Unlock()
		d.cookie(w, r, "", -1)
		reply(w, map[string]bool{"ok": true})
	case path == "api/state" && r.Method == http.MethodGet:
		v, err := d.state(r.Context())
		if err != nil {
			fail(w, 500, "Unable to load dashboard state")
			return
		}
		reply(w, v)
	case path == "api/stream" && r.Method == http.MethodGet:
		d.stream(w, r)
	case path == "api/activity" && r.Method == http.MethodGet:
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		a, err := d.cfg.Store.Activities(r.Context(), r.URL.Query().Get("session"), before, 100)
		if err != nil {
			fail(w, 500, "Unable to load activity")
			return
		}
		reply(w, a)
	case path == "api/payload" && r.Method == http.MethodGet:
		id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		if err != nil || id < 1 {
			fail(w, 400, "Invalid call ID")
			return
		}
		p, found, err := d.cfg.Store.Payload(r.Context(), id)
		if err != nil {
			fail(w, 500, "Unable to load payload")
			return
		}
		if !found {
			fail(w, 404, "Payload not captured or expired")
			return
		}
		reply(w, p)
	case path == "api/payload-capture" && r.Method == http.MethodPost:
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if err := decode(w, r, &body, 1024); err != nil {
			fail(w, 400, "Invalid setting")
			return
		}
		if err := d.cfg.Store.SetPayloadCapture(r.Context(), body.Enabled); err != nil {
			fail(w, 500, "Unable to update capture")
			return
		}
		reply(w, map[string]bool{"ok": true})
	case path == "api/payload-clear" && r.Method == http.MethodPost:
		if err := d.cfg.Store.ClearPayloads(r.Context()); err != nil {
			fail(w, 500, "Unable to clear payloads")
			return
		}
		reply(w, map[string]bool{"ok": true})
	case path == "api/tools" && r.Method == http.MethodGet:
		reply(w, d.cfg.MCP.DashboardTools())
	case path == "api/job" && r.Method == http.MethodGet:
		cursor, err := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
		if r.URL.Query().Get("cursor") == "" {
			cursor = 0
			err = nil
		}
		if err != nil || cursor < 0 {
			fail(w, 400, "Invalid cursor")
			return
		}
		p, err := d.cfg.Processes.Poll(r.URL.Query().Get("id"), cursor)
		if err != nil {
			fail(w, 404, "Job not found")
			return
		}
		reply(w, p)
	case path == "api/action" && r.Method == http.MethodPost:
		d.action(w, r)
	default:
		fail(w, 404, "Unknown dashboard route")
	}
}
func (d *Dashboard) secure(r *http.Request) bool {
	if r.TLS != nil || strings.HasPrefix(d.cfg.PublicURL, "https://") {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	requestHost := r.Host
	if h, _, e := net.SplitHostPort(requestHost); e == nil {
		requestHost = h
	}
	return ip != nil && ip.IsLoopback() && (requestHost == "localhost" || requestHost == "127.0.0.1" || requestHost == "[::1]" || requestHost == "::1")
}
func (d *Dashboard) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if d.cfg.PublicURL != "" {
		p, err := url.Parse(d.cfg.PublicURL)
		return err == nil && u.Scheme == p.Scheme && u.Host == p.Host
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return u.Host == r.Host && u.Scheme == scheme
}
func (d *Dashboard) cookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "codeforge_dashboard", Value: value, Path: "/dashboard/", HttpOnly: true, Secure: r.TLS != nil || strings.HasPrefix(d.cfg.PublicURL, "https://"), SameSite: http.SameSiteStrictMode, MaxAge: maxAge})
}
func (d *Dashboard) authorized(r *http.Request) bool {
	c, err := r.Cookie("codeforge_dashboard")
	if err != nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	exp, ok := d.sessions[c.Value]
	if ok && time.Now().Before(exp) {
		return true
	}
	delete(d.sessions, c.Value)
	return false
}
func (d *Dashboard) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := decode(w, r, &body, 4096); err != nil {
		fail(w, 400, "Invalid login")
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	if now.Sub(d.lastFailure) > time.Minute {
		d.failures = 0
	}
	if d.failures >= 5 {
		fail(w, 429, "Too many attempts; try again later")
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Password), []byte(d.cfg.Password)) != 1 {
		d.failures++
		d.lastFailure = now
		fail(w, 401, "Invalid password")
		return
	}
	d.failures = 0
	for k, exp := range d.sessions {
		if now.After(exp) {
			delete(d.sessions, k)
		}
	}
	if len(d.sessions) >= 32 {
		fail(w, 429, "Too many dashboard sessions")
		return
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		fail(w, 500, "Unable to create session")
		return
	}
	token := hex.EncodeToString(raw[:])
	d.sessions[token] = now.Add(12 * time.Hour)
	d.cookie(w, r, token, 12*3600)
	reply(w, map[string]bool{"ok": true})
}

type subscription struct {
	ID             string     `json:"id"`
	Event          string     `json:"event"`
	CWD            string     `json:"cwd"`
	Name           string     `json:"name,omitempty"`
	Active         bool       `json:"active"`
	Verified       bool       `json:"verified"`
	LastDeliveryAt *time.Time `json:"last_delivery_at,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}
type snapshot struct {
	Sessions       []storage.Conversation      `json:"sessions"`
	Stats          storage.ActivityStats       `json:"stats"`
	Activity       []storage.Activity          `json:"activity"`
	Jobs           []process.ProcessSummary    `json:"jobs"`
	Workspaces     []storage.WorkspaceOverview `json:"workspaces"`
	Subscriptions  []subscription              `json:"subscriptions"`
	Estimates      []storage.JobEstimate       `json:"estimates"`
	TaskEstimates  []storage.TaskEstimate      `json:"task_estimates"`
	PayloadCapture bool                        `json:"payload_capture"`
	Root           string                      `json:"root"`
	Version        string                      `json:"version"`
	UptimeSeconds  int64                       `json:"uptime_seconds"`
	HeapBytes      uint64                      `json:"heap_bytes"`
	Goroutines     int                         `json:"goroutines"`
}

func (d *Dashboard) state(ctx context.Context) (snapshot, error) {
	var s snapshot
	var err error
	s.Sessions, s.Stats, err = d.cfg.Store.ActivityOverview(ctx)
	if err != nil {
		return s, err
	}
	s.Activity, err = d.cfg.Store.Activities(ctx, "", 0, 100)
	if err != nil {
		return s, err
	}
	s.Workspaces, err = d.cfg.Store.WorkspaceOverview(ctx)
	if err != nil {
		return s, err
	}
	s.Estimates, err = d.cfg.Store.JobEstimates(ctx)
	if err != nil {
		return s, err
	}
	s.TaskEstimates, err = d.cfg.Store.TaskEstimates(ctx)
	if err != nil {
		return s, err
	}
	s.PayloadCapture, err = d.cfg.Store.PayloadCapture(ctx)
	if err != nil {
		return s, err
	}
	s.Jobs = d.cfg.Processes.List()
	s.Subscriptions = []subscription{}
	if d.cfg.Webhooks != nil {
		targets, err := d.cfg.Webhooks.ListWebhooks(ctx, events.ListWebhooksRequest{})
		if err != nil {
			return s, err
		}
		for _, t := range targets.Targets {
			cwd, _ := t.Arguments["cwd"].(string)
			name, _ := t.Arguments["name"].(string)
			s.Subscriptions = append(s.Subscriptions, subscription{ID: t.ID, Event: t.EventName, CWD: cwd, Name: name, Active: t.Status.Active && (t.ExpiresAt == nil || time.Now().Before(*t.ExpiresAt)), Verified: t.VerifiedAt != nil, LastDeliveryAt: t.Status.LastDeliveryAt, LastError: string(t.Status.LastError), ExpiresAt: t.ExpiresAt})
		}
	}
	s.Root = d.cfg.Root
	s.Version = d.cfg.Version
	s.UptimeSeconds = int64(time.Since(d.started).Seconds())
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	s.HeapBytes = mem.Alloc
	s.Goroutines = runtime.NumGoroutine()
	return s, nil
}
func (d *Dashboard) stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, "Streaming unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if !d.authorized(r) {
			return
		}
		s, err := d.state(r.Context())
		if err != nil {
			return
		}
		data, err := json.Marshal(s)
		if err != nil {
			return
		}
		if _, err = fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

// Mutations are dispatched through the same registered MCP tools, preserving
// input schemas, workflow gates, process policies and activity logging.
func (d *Dashboard) action(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := decode(w, r, &body, 1<<20); err != nil {
		fail(w, 400, "Invalid action")
		return
	}
	if body.Arguments == nil {
		body.Arguments = map[string]any{}
	}
	switch body.Name {
	case "job_control":
		if body.Arguments["action"] != "start" {
			id, _ := body.Arguments["id"].(string)
			found := false
			for _, job := range d.cfg.Processes.List() {
				if job.SessionID == id {
					body.Arguments["cwd"] = job.CWD
					found = true
					break
				}
			}
			if !found {
				fail(w, 404, "Job not found")
				return
			}
		}
	case "plan", "todo", "workspace", "doctor", "read", "find", "search":
	default:
		fail(w, 403, "Tool not exposed to dashboard actions")
		return
	}
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": body.Name, "arguments": body.Arguments}})
	if err != nil {
		fail(w, 400, "Invalid action arguments")
		return
	}
	req := httptest.NewRequestWithContext(mcp.DashboardContext(r.Context()), http.MethodPost, "http://localhost/mcp", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if d.cfg.APIKey != "" {
		req.Header.Set("X-API-Key", d.cfg.APIKey)
	}
	rec := httptest.NewRecorder()
	d.cfg.ToolHandler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		fail(w, 502, "Tool transport rejected action")
		return
	}
	var result struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		fail(w, 502, "Invalid tool response")
		return
	}
	if result.Error != nil {
		fail(w, 400, result.Error.Message)
		return
	}
	if len(result.Result) == 0 {
		fail(w, 502, "Missing tool result")
		return
	}
	reply(w, result.Result)
}
func decode(w http.ResponseWriter, r *http.Request, out any, max int64) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, max))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}
func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
