package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type toolMetric struct {
	Calls         uint64
	Errors        uint64
	DurationNanos uint64
}

type serverMetrics struct {
	mu           sync.Mutex
	HTTPRequests uint64
	HTTPErrors   uint64
	ActiveTools  int64
	Tools        map[string]toolMetric
}

func newServerMetrics() *serverMetrics {
	return &serverMetrics{Tools: make(map[string]toolMetric)}
}

func (m *serverMetrics) toolStarted() {
	m.mu.Lock()
	m.ActiveTools++
	m.mu.Unlock()
}

func (m *serverMetrics) toolFinished(name string, duration time.Duration, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ActiveTools--
	metric := m.Tools[name]
	metric.Calls++
	metric.DurationNanos += uint64(duration)
	if err != nil {
		metric.Errors++
	}
	m.Tools[name] = metric
}

func (m *serverMetrics) httpFinished(status int) {
	m.mu.Lock()
	m.HTTPRequests++
	if status >= http.StatusInternalServerError {
		m.HTTPErrors++
	}
	m.mu.Unlock()
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusRecorder) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (s *Server) observeHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		s.metrics.httpFinished(recorder.status)
	})
}

func (s *Server) metricsHandler(w http.ResponseWriter, _ *http.Request) {
	s.metrics.mu.Lock()
	httpRequests := s.metrics.HTTPRequests
	httpErrors := s.metrics.HTTPErrors
	active := s.metrics.ActiveTools
	tools := make(map[string]toolMetric, len(s.metrics.Tools))
	for name, metric := range s.metrics.Tools {
		tools[name] = metric
	}
	s.metrics.mu.Unlock()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w, "# TYPE codeforge_http_requests_total counter\ncodeforge_http_requests_total %d\n", httpRequests)
	fmt.Fprintf(w, "# TYPE codeforge_http_errors_total counter\ncodeforge_http_errors_total %d\n", httpErrors)
	fmt.Fprintf(w, "# TYPE codeforge_tool_active gauge\ncodeforge_tool_active %d\n", active)
	fmt.Fprintf(w, "# TYPE codeforge_go_goroutines gauge\ncodeforge_go_goroutines %d\n", runtime.NumGoroutine())
	fmt.Fprintf(w, "# TYPE codeforge_go_alloc_bytes gauge\ncodeforge_go_alloc_bytes %d\n", mem.Alloc)

	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "# TYPE codeforge_tool_calls_total counter")
	fmt.Fprintln(w, "# TYPE codeforge_tool_errors_total counter")
	fmt.Fprintln(w, "# TYPE codeforge_tool_duration_seconds_sum counter")
	for _, name := range names {
		metric := tools[name]
		label := escapePrometheusLabel(name)
		fmt.Fprintf(w, "codeforge_tool_calls_total{tool=\"%s\"} %d\n", label, metric.Calls)
		fmt.Fprintf(w, "codeforge_tool_errors_total{tool=\"%s\"} %d\n", label, metric.Errors)
		fmt.Fprintf(w, "codeforge_tool_duration_seconds_sum{tool=\"%s\"} %.9f\n", label, float64(metric.DurationNanos)/float64(time.Second))
	}
}

func escapePrometheusLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return strings.ReplaceAll(value, "\n", `\n`)
}

func (s *Server) healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) readyHandler(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	check := s.readinessCheck
	closed := s.registrationClosed
	s.mu.RUnlock()
	if !closed {
		http.Error(w, "registration not frozen", http.StatusServiceUnavailable)
		return
	}
	if check != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		err := check(ctx)
		cancel()
		if err != nil {
			http.Error(w, "not ready: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ready\n"))
}

type SelfTestCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type SelfTestResult struct {
	OK         bool            `json:"ok"`
	ToolCount  int             `json:"tool_count"`
	SkillCount int             `json:"skill_count"`
	Checks     []SelfTestCheck `json:"checks"`
}

func (s *Server) SelfTest() SelfTestResult {
	s.mu.RLock()
	closed := s.registrationClosed
	tools := make([]*sdkmcp.Tool, 0, len(s.tools))
	for _, tool := range s.tools {
		tools = append(tools, tool)
	}
	skills := make([]SkillEntry, 0, len(s.skills.entries))
	for _, skill := range s.skills.entries {
		skills = append(skills, cloneSkillEntry(skill))
	}
	s.mu.RUnlock()

	result := SelfTestResult{OK: true, ToolCount: len(tools), SkillCount: len(skills)}
	registrationStatus := "ok"
	registrationDetail := "registration is frozen"
	if !closed {
		registrationStatus = "warning"
		registrationDetail = "registration remains open until HTTPHandler is created"
	}
	result.Checks = append(result.Checks, SelfTestCheck{Name: "registration", Status: registrationStatus, Detail: registrationDetail})

	toolProblems := make([]string, 0)
	for _, tool := range tools {
		if strings.TrimSpace(tool.Title) == "" || strings.TrimSpace(tool.Description) == "" || tool.Annotations == nil || tool.InputSchema == nil || tool.OutputSchema == nil {
			toolProblems = append(toolProblems, tool.Name)
			continue
		}
		if _, err := json.Marshal(tool.InputSchema); err != nil {
			toolProblems = append(toolProblems, tool.Name+":input-schema")
		}
		if _, err := json.Marshal(tool.OutputSchema); err != nil {
			toolProblems = append(toolProblems, tool.Name+":output-schema")
		}
	}
	if len(toolProblems) == 0 {
		result.Checks = append(result.Checks, SelfTestCheck{Name: "tool_contract", Status: "ok", Detail: fmt.Sprintf("%d tools have titles, descriptions, annotations, and schemas", len(tools))})
	} else {
		result.OK = false
		result.Checks = append(result.Checks, SelfTestCheck{Name: "tool_contract", Status: "error", Detail: strings.Join(toolProblems, ", ")})
	}

	skillProblems := make([]string, 0)
	for _, skill := range skills {
		if len(skill.Resources) == 0 {
			skillProblems = append(skillProblems, skill.URI+":no-resources")
			continue
		}
		hasRoot := false
		for _, resource := range skill.Resources {
			if resource.URI == skill.URI {
				hasRoot = true
			}
			if !strings.HasPrefix(resource.Digest, "sha256:") || len(resource.Digest) != len("sha256:")+64 {
				skillProblems = append(skillProblems, resource.URI+":bad-digest")
			}
		}
		if !hasRoot {
			skillProblems = append(skillProblems, skill.URI+":root-missing")
		}
	}
	if len(skillProblems) == 0 {
		result.Checks = append(result.Checks, SelfTestCheck{Name: "skills_contract", Status: "ok", Detail: fmt.Sprintf("%d skills have complete manifests", len(skills))})
	} else {
		result.OK = false
		result.Checks = append(result.Checks, SelfTestCheck{Name: "skills_contract", Status: "error", Detail: strings.Join(skillProblems, ", ")})
	}
	return result
}

type callRequestContextKey struct{}

func withCallRequest(ctx context.Context, req *sdkmcp.CallToolRequest) context.Context {
	return context.WithValue(ctx, callRequestContextKey{}, req)
}

func ReportProgress(ctx context.Context, message string, progress, total float64) error {
	req, _ := ctx.Value(callRequestContextKey{}).(*sdkmcp.CallToolRequest)
	if req == nil || req.Params == nil || req.Session == nil {
		return nil
	}
	token := req.Params.GetProgressToken()
	if token == nil {
		return nil
	}
	return req.Session.NotifyProgress(ctx, &sdkmcp.ProgressNotificationParams{
		ProgressToken: token,
		Message:       message,
		Progress:      progress,
		Total:         total,
	})
}
