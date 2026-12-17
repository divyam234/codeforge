package process

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Manager struct {
	root               string
	policy             string
	allowed            map[string]struct{}
	environmentPolicy  string
	allowedEnvironment map[string]struct{}
	shell              string
	defaultTimeout     time.Duration
	maxOutput          int
	sem                chan struct{}
	mu                 sync.RWMutex
	processes          map[string]*running
	names              map[string]string
}

type StartRequest struct {
	Name            string              `json:"name,omitempty" jsonschema:"Optional stable process name, unique until the retained process is forgotten."`
	Command         string              `json:"command,omitempty" jsonschema:"Shell command string. Use only when shell features are needed."`
	Argv            []string            `json:"argv,omitempty" jsonschema:"Executable and arguments. Prefer this for simple commands."`
	CWD             string              `json:"cwd,omitempty" jsonschema:"Working directory relative to the command base directory."`
	Environment     map[string]string   `json:"environment,omitempty" jsonschema:"Additional environment variables for this command."`
	TimeoutSeconds  int                 `json:"timeout_seconds,omitempty" jsonschema:"Hard supervisor timeout in seconds, up to 3600."`
	Ready           *ReadyCondition     `json:"ready,omitempty" jsonschema:"Optional readiness conditions. All supplied conditions must pass before start returns."`
	Restart         string              `json:"restart,omitempty" jsonschema:"Automatic restart policy: no, on-failure, or always. Defaults to no."`
	BaseDir         string              `json:"-"`
	OnFinish        func(JobCompletion) `json:"-"`
	PTY             bool                `json:"pty,omitempty"`
	ExpectedSeconds int                 `json:"expected_seconds,omitempty"`
}

type StartResult struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name,omitempty"`
	Status    string `json:"status"`
	Ready     bool   `json:"ready"`
	Restart   string `json:"restart"`
	CWD       string `json:"cwd"`
	Command   string `json:"command"`
}

type RunResult struct {
	Mode             string `json:"mode"`
	Status           string `json:"status"`
	Command          string `json:"command"`
	CWD              string `json:"cwd"`
	Output           string `json:"output"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	DurationMS       int64  `json:"duration_ms"`
	Truncated        bool   `json:"truncated"`
	SessionID        string `json:"session_id,omitempty"`
	NextCursor       int64  `json:"next_cursor,omitempty"`
	OutputBaseCursor int64  `json:"output_base_cursor,omitempty"`
}

type PollResult struct {
	SessionID        string `json:"session_id"`
	Name             string `json:"name,omitempty"`
	Status           string `json:"status"`
	Ready            bool   `json:"ready"`
	Restart          string `json:"restart"`
	Generation       int    `json:"generation"`
	Output           string `json:"output"`
	OutputBaseCursor int64  `json:"output_base_cursor"`
	NextCursor       int64  `json:"next_cursor"`
	CursorWasStale   bool   `json:"cursor_was_stale"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	StartedAt        string `json:"started_at"`
	FinishedAt       string `json:"finished_at,omitempty"`
	DurationMS       int64  `json:"duration_ms"`
	Truncated        bool   `json:"truncated"`
}

type ProcessSummary struct {
	ExpectedSeconds int    `json:"expected_seconds,omitempty"`
	PTY             bool   `json:"pty,omitempty"`
	SessionID       string `json:"session_id"`
	Name            string `json:"name,omitempty"`
	Status          string `json:"status"`
	Ready           bool   `json:"ready"`
	Restart         string `json:"restart"`
	Generation      int    `json:"generation"`
	Command         string `json:"command"`
	CWD             string `json:"cwd"`
	StartedAt       string `json:"started_at"`
	FinishedAt      string `json:"finished_at,omitempty"`
}

type running struct {
	id               string
	name             string
	command          string
	cwd              string
	absCWD           string
	request          StartRequest
	restart          string
	generation       int
	ready            bool
	readyCursor      int64
	stopRequested    bool
	cmd              *exec.Cmd
	cancel           context.CancelFunc
	stdin            io.WriteCloser
	terminal         *os.File
	drain, drainStop chan struct{}
	output           *limitedBuffer
	started          time.Time
	finished         time.Time
	done             chan struct{}
	mu               sync.RWMutex
	status           string
	exitCode         *int
}

type limitedBuffer struct {
	mu        sync.RWMutex
	data      []byte
	base      int64
	max       int
	truncated bool
}

func NewManager(root, policy string, allowed map[string]struct{}, shell string, maxConcurrent, maxOutput int, timeout time.Duration, environmentPolicy string, allowedEnvironment map[string]struct{}) *Manager {
	return &Manager{
		root: root, policy: policy, allowed: allowed, shell: shell,
		environmentPolicy: environmentPolicy, allowedEnvironment: allowedEnvironment,
		sem: make(chan struct{}, maxConcurrent), maxOutput: maxOutput,
		defaultTimeout: timeout, processes: make(map[string]*running), names: make(map[string]string),
	}
}

func (m *Manager) Policy() string { return m.policy }

func (m *Manager) EnvironmentPolicy() string { return m.environmentPolicy }

func (m *Manager) Shell() string { return m.shell }

func (m *Manager) AllowedCommands() []string { return sortedSet(m.allowed) }

func (m *Manager) AllowedEnvironment() []string { return sortedSet(m.allowedEnvironment) }

func sortedSet(values map[string]struct{}) []string {
	items := make([]string, 0, len(values))
	for item := range values {
		items = append(items, item)
	}
	sort.Strings(items)
	return items
}

func (m *Manager) Run(req StartRequest, yield time.Duration) (RunResult, error) {
	if yield < 0 {
		return RunResult{}, errors.New("foreground yield cannot be negative")
	}
	if yield == 0 {
		yield = 10 * time.Second
	}
	if yield > 30*time.Second {
		return RunResult{}, errors.New("foreground yield cannot exceed 30 seconds")
	}
	start, err := m.start(req)
	if err != nil {
		return RunResult{}, err
	}
	p, err := m.get(start.SessionID)
	if err != nil {
		return RunResult{}, err
	}
	timer := time.NewTimer(yield)
	defer timer.Stop()
	select {
	case <-p.done:
		poll, err := m.Poll(start.SessionID, 0)
		if err != nil {
			return RunResult{}, err
		}
		_ = m.Forget(start.SessionID)
		return RunResult{
			Mode: "completed", Status: poll.Status, Command: start.Command, CWD: start.CWD,
			Output: poll.Output, ExitCode: poll.ExitCode, DurationMS: poll.DurationMS, Truncated: poll.Truncated,
		}, nil
	case <-timer.C:
		poll, err := m.Poll(start.SessionID, 0)
		if err != nil {
			return RunResult{}, err
		}
		m.notifyOnExit(p, req.OnFinish)
		return RunResult{
			Mode: "background", Status: poll.Status, Command: start.Command, CWD: start.CWD,
			Output: poll.Output, ExitCode: poll.ExitCode, DurationMS: poll.DurationMS, Truncated: poll.Truncated,
			SessionID: start.SessionID, NextCursor: poll.NextCursor, OutputBaseCursor: poll.OutputBaseCursor,
		}, nil
	}
}

func (m *Manager) Start(req StartRequest) (StartResult, error) {
	start, err := m.start(req)
	if err == nil && req.OnFinish != nil {
		if p, lookupErr := m.get(start.SessionID); lookupErr == nil {
			m.notifyOnExit(p, req.OnFinish)
		}
	}
	return start, err
}

// JobCompletion contains only metadata; command lines and output can contain secrets.
type JobCompletion struct {
	SessionID  string `json:"session_id"`
	Name       string `json:"name,omitempty"`
	CWD        string `json:"cwd"`
	Status     string `json:"status"`
	Generation int    `json:"generation"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	FinishedAt string `json:"finished_at"`
	DurationMS int64  `json:"duration_ms"`
}

func (m *Manager) notifyOnExit(p *running, callback func(JobCompletion)) {
	if callback == nil {
		return
	}
	go func() {
		<-p.done
		p.mu.RLock()
		result := JobCompletion{SessionID: p.id, Name: p.name, CWD: p.cwd, Status: p.status, Generation: p.generation, ExitCode: p.exitCode, FinishedAt: p.finished.Format(time.RFC3339Nano), DurationMS: p.finished.Sub(p.started).Milliseconds()}
		p.mu.RUnlock()
		callback(result)
	}()
}

func (m *Manager) start(req StartRequest) (StartResult, error) {
	hasCommand := strings.TrimSpace(req.Command) != ""
	hasArgv := len(req.Argv) > 0
	if hasCommand == hasArgv {
		return StartResult{}, errors.New("provide exactly one of command or argv")
	}
	name, err := validateProcessName(req.Name)
	if err != nil {
		return StartResult{}, err
	}
	restart, err := normalizeRestartPolicy(req.Restart)
	if err != nil {
		return StartResult{}, err
	}
	if err := validateReadyCondition(req.Ready); err != nil {
		return StartResult{}, err
	}
	req.Name = name
	req.Restart = restart
	base, err := m.resolveBase(req.BaseDir)
	if err != nil {
		return StartResult{}, err
	}
	cwd, err := m.resolveCWD(base, req.CWD)
	if err != nil {
		return StartResult{}, err
	}
	if req.TimeoutSeconds < 0 {
		return StartResult{}, errors.New("timeout_seconds cannot be negative")
	}
	for key := range req.Environment {
		if !validEnvKey(key) {
			return StartResult{}, fmt.Errorf("invalid environment variable name %q", key)
		}
	}
	timeout := m.defaultTimeout
	if req.TimeoutSeconds > 0 {
		if req.TimeoutSeconds > 3600 {
			return StartResult{}, errors.New("timeout_seconds cannot exceed 3600")
		}
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}
	m.mu.RLock()
	_, duplicateName := m.names[name]
	m.mu.RUnlock()
	if name != "" && duplicateName {
		return StartResult{}, fmt.Errorf("process name %q is already retained", name)
	}
	select {
	case m.sem <- struct{}{}:
	default:
		return StartResult{}, errors.New("maximum concurrent process limit reached")
	}
	release := true
	defer func() {
		if release {
			<-m.sem
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	id, err := randomID()
	if err != nil {
		cancel()
		return StartResult{}, err
	}
	p := &running{
		id: id, name: name, cwd: m.relative(cwd), absCWD: cwd, request: req, restart: restart,
		cancel: cancel, output: &limitedBuffer{max: m.maxOutput}, started: time.Now().UTC(),
		status: "starting", done: make(chan struct{}),
	}
	m.mu.Lock()
	if name != "" {
		if _, exists := m.names[name]; exists {
			m.mu.Unlock()
			cancel()
			return StartResult{}, fmt.Errorf("process name %q is already retained", name)
		}
		m.names[name] = id
	}
	m.processes[id] = p
	m.mu.Unlock()
	registered := true
	defer func() {
		if release && registered {
			m.mu.Lock()
			delete(m.processes, id)
			if name != "" && m.names[name] == id {
				delete(m.names, name)
			}
			m.mu.Unlock()
		}
	}()
	if err := m.startGeneration(ctx, p); err != nil {
		cancel()
		return StartResult{}, err
	}
	release = false
	go m.wait(ctx, p)

	if req.Ready != nil {
		readyCtx, readyCancel := context.WithTimeout(ctx, readinessTimeout(req.Ready))
		err := m.waitGenerationReady(readyCtx, p, 1)
		readyCancel()
		if err != nil {
			_ = m.Cancel(id)
			<-p.done
			_ = m.Forget(id)
			registered = false
			return StartResult{}, fmt.Errorf("process readiness failed: %w", err)
		}
		p.mu.Lock()
		if p.generation == 1 && p.status == "running" {
			p.ready = true
		}
		p.mu.Unlock()
	}
	p.mu.RLock()
	result := StartResult{SessionID: id, Name: name, Status: p.status, Ready: p.ready, Restart: restart, CWD: p.cwd, Command: p.command}
	p.mu.RUnlock()
	registered = false
	return result, nil
}

func (m *Manager) command(ctx context.Context, req StartRequest) (*exec.Cmd, string, error) {
	if strings.TrimSpace(req.Command) != "" {
		if strings.ContainsRune(req.Command, '\x00') {
			return nil, "", errors.New("command contains NUL")
		}
		if m.policy == "allowlist" {
			return nil, "", errors.New("shell command strings are disabled by allowlist policy; use argv")
		}
		if runtime.GOOS == "windows" {
			return exec.CommandContext(ctx, m.shell, "/d", "/s", "/c", req.Command), req.Command, nil
		}
		return exec.CommandContext(ctx, m.shell, "-lc", req.Command), req.Command, nil
	}
	if strings.TrimSpace(req.Argv[0]) == "" {
		return nil, "", errors.New("argv[0] is empty")
	}
	for _, arg := range req.Argv {
		if strings.ContainsRune(arg, '\x00') {
			return nil, "", errors.New("argv contains NUL")
		}
	}
	if m.policy == "allowlist" {
		binary := filepath.Base(req.Argv[0])
		if binary != req.Argv[0] || strings.ContainsAny(req.Argv[0], `/\`) {
			return nil, "", errors.New("allowlist mode requires argv[0] to be a bare executable name")
		}
		if _, ok := m.allowed[binary]; !ok {
			return nil, "", fmt.Errorf("command %q is not allowed", binary)
		}
	}
	return exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...), quoteArgs(req.Argv), nil
}

func (m *Manager) wait(ctx context.Context, p *running) {
	defer func() {
		p.cancel()
		close(p.done)
		<-m.sem
	}()
	for {
		p.mu.RLock()
		cmd := p.cmd
		stdin := p.stdin
		terminal, drain, drainStop := p.terminal, p.drain, p.drainStop
		p.mu.RUnlock()
		err := cmd.Wait()
		if terminal != nil {
			finishTerminal(terminal, drainStop, drain)
		} else {
			_ = stdin.Close()
		}
		code := 0
		status := "succeeded"
		if err != nil {
			status = "failed"
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = "timed_out"
		}
		p.mu.Lock()
		cancelled := p.stopRequested || p.status == "cancelled"
		shouldRestart := !cancelled && ctx.Err() == nil && (p.restart == "always" || p.restart == "on-failure" && status == "failed")
		p.exitCode = &code
		if shouldRestart {
			p.status = "restarting"
			p.ready = false
			p.finished = time.Time{}
		} else {
			if !cancelled {
				p.status = status
			}
			p.finished = time.Now().UTC()
		}
		p.mu.Unlock()
		if !shouldRestart {
			return
		}
		_, _ = p.output.Write([]byte(fmt.Sprintf("\n[codeforge] restarting process after %s\n", status)))
		select {
		case <-ctx.Done():
			p.mu.Lock()
			if !p.stopRequested {
				p.status = "timed_out"
			}
			p.finished = time.Now().UTC()
			p.mu.Unlock()
			return
		case <-time.After(100 * time.Millisecond):
		}
		if err := m.startGeneration(ctx, p); err != nil {
			_, _ = p.output.Write([]byte("[codeforge] restart failed: " + err.Error() + "\n"))
			p.mu.Lock()
			p.status = "failed"
			p.finished = time.Now().UTC()
			p.mu.Unlock()
			return
		}
	}
}

func (m *Manager) Poll(id string, cursor int64) (PollResult, error) {
	if cursor < 0 {
		return PollResult{}, errors.New("cursor cannot be negative")
	}
	p, err := m.get(id)
	if err != nil {
		return PollResult{}, err
	}
	output, base, next, stale, truncated := p.output.read(cursor)
	p.mu.RLock()
	defer p.mu.RUnlock()
	end := time.Now().UTC()
	if !p.finished.IsZero() {
		end = p.finished
	}
	result := PollResult{
		SessionID: p.id, Name: p.name, Status: p.status, Ready: p.ready, Restart: p.restart, Generation: p.generation,
		Output: output, OutputBaseCursor: base, NextCursor: next, CursorWasStale: stale, ExitCode: p.exitCode,
		StartedAt: p.started.Format(time.RFC3339Nano), DurationMS: end.Sub(p.started).Milliseconds(), Truncated: truncated,
	}
	if !p.finished.IsZero() {
		result.FinishedAt = p.finished.Format(time.RFC3339Nano)
	}
	return result, nil
}

func (m *Manager) List() []ProcessSummary {
	m.mu.RLock()
	items := make([]*running, 0, len(m.processes))
	for _, p := range m.processes {
		items = append(items, p)
	}
	m.mu.RUnlock()
	sort.Slice(items, func(i, j int) bool { return items[i].started.After(items[j].started) })
	result := make([]ProcessSummary, 0, len(items))
	for _, p := range items {
		p.mu.RLock()
		summary := ProcessSummary{
			SessionID: p.id, Name: p.name, Status: p.status, Ready: p.ready, Restart: p.restart, Generation: p.generation,
			Command: p.command, CWD: p.cwd, StartedAt: p.started.Format(time.RFC3339Nano),
			PTY:             p.request.PTY,
			ExpectedSeconds: p.request.ExpectedSeconds,
		}
		if !p.finished.IsZero() {
			summary.FinishedAt = p.finished.Format(time.RFC3339Nano)
		}
		p.mu.RUnlock()
		result = append(result, summary)
	}
	return result
}

func (m *Manager) Forget(id string) error {
	p, err := m.get(id)
	if err != nil {
		return err
	}
	p.mu.RLock()
	running := p.status == "running" || p.status == "restarting" || p.status == "starting"
	name := p.name
	p.mu.RUnlock()
	if running {
		return errors.New("cannot forget a running process")
	}
	m.mu.Lock()
	delete(m.processes, p.id)
	if name != "" && m.names[name] == p.id {
		delete(m.names, name)
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) WriteStdin(id, input string, closeAfter bool) error {
	p, err := m.get(id)
	if err != nil {
		return err
	}
	p.mu.RLock()
	status := p.status
	stdin, terminal := p.stdin, p.terminal
	p.mu.RUnlock()
	if status != "running" {
		return errors.New("process is not running")
	}
	if input != "" {
		if _, err := io.WriteString(stdin, input); err != nil {
			return err
		}
	}
	if closeAfter {
		if terminal != nil {
			_, err := io.WriteString(stdin, "\x04")
			return err
		}
		return stdin.Close()
	}
	return nil
}

func (m *Manager) Cancel(id string) error {
	p, err := m.get(id)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.status != "running" && p.status != "starting" && p.status != "restarting" {
		p.mu.Unlock()
		return nil
	}
	p.stopRequested = true
	p.status = "cancelled"
	cmd := p.cmd
	cancel := p.cancel
	p.mu.Unlock()
	_ = killProcess(cmd)
	if cancel != nil {
		cancel()
	}
	return nil
}

func killProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	if runtime.GOOS != "windows" {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return cmd.Process.Kill()
}

func (m *Manager) get(id string) (*running, error) {
	m.mu.RLock()
	p := m.processes[id]
	if p == nil {
		if resolved := m.names[id]; resolved != "" {
			p = m.processes[resolved]
		}
	}
	m.mu.RUnlock()
	if p == nil {
		return nil, errors.New("unknown process session or name")
	}
	return p, nil
}

func (m *Manager) resolveBase(base string) (string, error) {
	if base == "" {
		base = m.root
	}
	if !filepath.IsAbs(base) {
		return "", errors.New("internal base directory must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	if !within(m.root, resolved) {
		return "", errors.New("base directory escapes workspace root")
	}
	return resolved, nil
}

func (m *Manager) resolveCWD(base, rel string) (string, error) {
	if rel == "" || rel == "." {
		return base, nil
	}
	if filepath.IsAbs(rel) {
		return "", errors.New("cwd must be relative to the command base directory")
	}
	candidate := filepath.Join(base, filepath.Clean(rel))
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	if !within(base, resolved) {
		return "", errors.New("cwd escapes command base directory")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("cwd is not a directory")
	}
	return resolved, nil
}

func within(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (m *Manager) relative(abs string) string {
	rel, err := filepath.Rel(m.root, abs)
	if err != nil || rel == "." {
		return "."
	}
	return filepath.ToSlash(rel)
}

func (m *Manager) commandEnvironment(custom map[string]string) []string {
	var base []string
	switch m.environmentPolicy {
	case "clean":
		base = nil
	case "allowlist":
		base = filterEnvironment(os.Environ(), m.allowedEnvironment)
	default:
		base = os.Environ()
	}
	return mergeEnvironment(base, custom)
}

func filterEnvironment(base []string, allowed map[string]struct{}) []string {
	result := make([]string, 0, len(base))
	for _, item := range base {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		if _, ok := allowed[key]; ok {
			result = append(result, item)
		}
	}
	return result
}

func mergeEnvironment(base []string, custom map[string]string) []string {
	values := make(map[string]string)
	for _, item := range base {
		if key, value, ok := strings.Cut(item, "="); ok {
			values[key] = value
		}
	}
	for key, value := range custom {
		if validEnvKey(key) {
			values[key] = value
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

func validEnvKey(key string) bool {
	if key == "" || strings.ContainsAny(key, "=\x00") {
		return false
	}
	for i, r := range key {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func randomID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return "proc_" + hex.EncodeToString(value[:]), nil
}

func quoteArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		if arg == "" || strings.ContainsAny(arg, " \t\n\"'") {
			quoted[i] = fmt.Sprintf("%q", arg)
		} else {
			quoted[i] = arg
		}
	}
	return strings.Join(quoted, " ")
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	original := len(p)
	b.data = append(b.data, p...)
	if len(b.data) > b.max {
		drop := len(b.data) - b.max
		b.data = append([]byte(nil), b.data[drop:]...)
		b.base += int64(drop)
		b.truncated = true
	}
	return original, nil
}

func (b *limitedBuffer) read(cursor int64) (string, int64, int64, bool, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	stale := cursor < b.base
	if cursor < b.base {
		cursor = b.base
	}
	end := b.base + int64(len(b.data))
	if cursor > end {
		cursor = end
	}
	start := cursor - b.base
	return string(bytes.Clone(b.data[start:])), b.base, end, stale, b.truncated
}
