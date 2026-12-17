package process

import (
	"context"
	"errors"
	"fmt"
	"github.com/creack/pty"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type ReadyCondition struct {
	Log            string `json:"log,omitempty" jsonschema:"Optional regular expression that must match process output."`
	Port           int    `json:"port,omitempty" jsonschema:"Optional TCP port that must accept connections."`
	Host           string `json:"host,omitempty" jsonschema:"TCP readiness host. Defaults to 127.0.0.1."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Readiness timeout in seconds. Defaults to 30, maximum 300."`
}

type WaitResult struct {
	Condition string     `json:"condition"`
	Pattern   string     `json:"pattern,omitempty"`
	Satisfied bool       `json:"satisfied"`
	TimedOut  bool       `json:"timed_out,omitempty"`
	Poll      PollResult `json:"poll"`
}

func normalizeRestartPolicy(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "no", nil
	}
	switch value {
	case "no", "on-failure", "always":
		return value, nil
	default:
		return "", errors.New("restart must be no, on-failure, or always")
	}
}

func validateProcessName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	if len(name) > 64 {
		return "", errors.New("process name cannot exceed 64 characters")
	}
	for _, ch := range name {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' {
			continue
		}
		return "", fmt.Errorf("process name %q contains invalid character %q", name, ch)
	}
	return name, nil
}

func validateReadyCondition(ready *ReadyCondition) error {
	if ready == nil {
		return nil
	}
	if strings.TrimSpace(ready.Log) == "" && ready.Port == 0 {
		return errors.New("ready requires log, port, or both")
	}
	if ready.Log != "" {
		if _, err := regexp.Compile(ready.Log); err != nil {
			return fmt.Errorf("invalid ready.log regular expression: %w", err)
		}
	}
	if ready.Port < 0 || ready.Port > 65535 {
		return errors.New("ready.port must be between 1 and 65535")
	}
	if ready.TimeoutSeconds < 0 || ready.TimeoutSeconds > 300 {
		return errors.New("ready.timeout_seconds must be between 1 and 300")
	}
	return nil
}

func readinessTimeout(ready *ReadyCondition) time.Duration {
	if ready == nil || ready.TimeoutSeconds == 0 {
		return 30 * time.Second
	}
	return time.Duration(ready.TimeoutSeconds) * time.Second
}

func (m *Manager) prepareCommand(ctx context.Context, req StartRequest, cwd string, output *limitedBuffer) (*exec.Cmd, string, ioWriteCloser, error) {
	cmd, display, err := m.command(ctx, req)
	if err != nil {
		return nil, "", nil, err
	}
	cmd.Dir = cwd
	cmd.Env = m.commandEnvironment(req.Environment)
	if runtime.GOOS != "windows" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	cmd.Cancel = func() error { return killProcess(cmd) }
	cmd.WaitDelay = 2 * time.Second
	if req.PTY {
		if m.policy != "unrestricted" {
			return nil, "", nil, errors.New("PTY requires unrestricted command policy")
		}
		cmd.SysProcAttr = nil
		cmd.Env = append(cmd.Env, "TERM=xterm-256color")
		return cmd, display, nil, nil
	}
	cmd.Stdout = output
	cmd.Stderr = output
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", nil, err
	}
	return cmd, display, stdin, nil
}

// ioWriteCloser is the subset returned by exec.Cmd.StdinPipe. Naming the
// interface here keeps process setup helpers independent from concrete pipe types.
type ioWriteCloser interface {
	Write([]byte) (int, error)
	Close() error
}

func (m *Manager) startGeneration(ctx context.Context, p *running) error {
	cursor := p.output.endCursor()
	cmd, display, stdin, err := m.prepareCommand(ctx, p.request, p.absCWD, p.output)
	if err != nil {
		return err
	}
	var terminal *os.File
	var drain, drainStop chan struct{}
	if p.request.PTY {
		terminal, err = pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 100})
		if err != nil {
			return err
		}
		stdin = terminal
		drain = make(chan struct{})
		drainStop = make(chan struct{})
		go drainTerminal(terminal, p.output, drainStop, drain)
	} else if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}
	p.mu.Lock()
	p.cmd = cmd
	p.stdin = stdin
	p.terminal = terminal
	p.drain = drain
	p.drainStop = drainStop
	p.command = display
	p.generation++
	p.status = "running"
	p.readyCursor = cursor
	p.ready = p.request.Ready == nil
	p.exitCode = nil
	p.finished = time.Time{}
	generation := p.generation
	p.mu.Unlock()
	if p.request.Ready != nil {
		go m.watchReadiness(ctx, p, generation)
	}
	return nil
}

func (m *Manager) watchReadiness(ctx context.Context, p *running, generation int) {
	readyCtx, cancel := context.WithTimeout(ctx, readinessTimeout(p.request.Ready))
	defer cancel()
	if err := m.waitGenerationReady(readyCtx, p, generation); err != nil {
		return
	}
	p.mu.Lock()
	if p.generation == generation && p.status == "running" {
		p.ready = true
	}
	p.mu.Unlock()
}

func (m *Manager) waitGenerationReady(ctx context.Context, p *running, generation int) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready, terminal, err := m.generationReadiness(p, generation)
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		if terminal {
			return errors.New("process exited before readiness conditions were satisfied")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) generationReadiness(p *running, generation int) (ready bool, terminal bool, err error) {
	p.mu.RLock()
	if p.generation != generation {
		p.mu.RUnlock()
		return false, false, nil
	}
	condition := p.request.Ready
	status := p.status
	cursor := p.readyCursor
	alreadyReady := p.ready
	p.mu.RUnlock()
	if alreadyReady || condition == nil {
		return true, false, nil
	}
	if status != "running" {
		return false, true, nil
	}
	logReady := strings.TrimSpace(condition.Log) == ""
	if !logReady {
		output, _, _, _, _ := p.output.read(cursor)
		matched, matchErr := regexp.MatchString(condition.Log, output)
		if matchErr != nil {
			return false, false, matchErr
		}
		logReady = matched
	}
	portReady := condition.Port == 0
	if !portReady {
		host := strings.TrimSpace(condition.Host)
		if host == "" {
			host = "127.0.0.1"
		}
		connection, dialErr := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(condition.Port)), 100*time.Millisecond)
		if dialErr == nil {
			portReady = true
			_ = connection.Close()
		}
	}
	return logReady && portReady, false, nil
}

func (m *Manager) Wait(ctx context.Context, ref, condition, pattern string, cursor int64, timeout time.Duration) (WaitResult, error) {
	if cursor < 0 {
		return WaitResult{}, errors.New("cursor cannot be negative")
	}
	if _, err := m.get(ref); err != nil {
		return WaitResult{}, err
	}
	condition = strings.ToLower(strings.TrimSpace(condition))
	if condition == "" {
		condition = "exit"
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > time.Hour {
		return WaitResult{}, errors.New("wait timeout cannot exceed 3600 seconds")
	}
	var patternRE *regexp.Regexp
	if condition == "pattern" {
		if strings.TrimSpace(pattern) == "" {
			return WaitResult{}, errors.New("pattern is required when waiting for pattern")
		}
		compiled, compileErr := regexp.Compile(pattern)
		if compileErr != nil {
			return WaitResult{}, fmt.Errorf("invalid wait pattern: %w", compileErr)
		}
		patternRE = compiled
	} else if condition != "ready" && condition != "exit" {
		return WaitResult{}, errors.New("wait condition must be ready, exit, or pattern")
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		poll, pollErr := m.Poll(ref, cursor)
		if pollErr != nil {
			return WaitResult{}, pollErr
		}
		satisfied := false
		switch condition {
		case "ready":
			satisfied = poll.Ready
		case "exit":
			satisfied = poll.Status != "running" && poll.Status != "restarting"
		case "pattern":
			satisfied = patternRE.MatchString(poll.Output)
		}
		if satisfied {
			return WaitResult{Condition: condition, Pattern: pattern, Satisfied: true, Poll: poll}, nil
		}
		if poll.Status != "running" && poll.Status != "restarting" {
			return WaitResult{Condition: condition, Pattern: pattern, Poll: poll}, nil
		}
		select {
		case <-waitCtx.Done():
			poll, _ = m.Poll(ref, cursor)
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return WaitResult{Condition: condition, Pattern: pattern, TimedOut: true, Poll: poll}, nil
			}
			return WaitResult{}, waitCtx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) Signal(ref, signal string) error {
	p, err := m.get(ref)
	if err != nil {
		return err
	}
	p.mu.RLock()
	cmd := p.cmd
	status := p.status
	p.mu.RUnlock()
	if status != "running" || cmd == nil || cmd.Process == nil {
		return errors.New("process is not running")
	}
	return signalProcess(cmd, signal)
}

func signalProcess(cmd *exec.Cmd, name string) error {
	name = strings.ToUpper(strings.TrimSpace(name))
	if name == "" {
		name = "SIGTERM"
	}
	if runtime.GOOS == "windows" {
		if name != "SIGKILL" && name != "SIGTERM" {
			return fmt.Errorf("signal %s is not supported on Windows", name)
		}
		return cmd.Process.Kill()
	}
	var signal syscall.Signal
	switch name {
	case "SIGINT":
		signal = syscall.SIGINT
	case "SIGTERM":
		signal = syscall.SIGTERM
	case "SIGHUP":
		signal = syscall.SIGHUP
	case "SIGQUIT":
		signal = syscall.SIGQUIT
	case "SIGKILL":
		signal = syscall.SIGKILL
	default:
		return fmt.Errorf("unsupported signal %q", name)
	}
	if err := syscall.Kill(-cmd.Process.Pid, signal); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return nil
}

func (m *Manager) Restart(ref string) (StartResult, error) {
	p, err := m.get(ref)
	if err != nil {
		return StartResult{}, err
	}
	p.mu.RLock()
	req := p.request
	done := p.done
	p.mu.RUnlock()
	if err := m.Cancel(ref); err != nil {
		return StartResult{}, err
	}
	<-done
	if err := m.Forget(ref); err != nil {
		return StartResult{}, err
	}
	return m.Start(req)
}

func (b *limitedBuffer) endCursor() int64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.base + int64(len(b.data))
}
