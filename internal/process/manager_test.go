package process

import (
	"context"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testShell() string {
	if shell, err := exec.LookPath("bash"); err == nil {
		return shell
	}
	if shell, err := exec.LookPath("sh"); err == nil {
		return shell
	}
	return "/bin/sh"
}

func newTestManager(t *testing.T, policy string, maxOutput int) *Manager {
	t.Helper()
	return newTestManagerWithEnvPolicy(t, policy, maxOutput, "inherit", nil)
}

func newTestManagerWithEnvPolicy(t *testing.T, policy string, maxOutput int, environmentPolicy string, allowedEnvironment map[string]struct{}) *Manager {
	t.Helper()
	return NewManager(t.TempDir(), policy, map[string]struct{}{"printf": {}, "sh": {}}, testShell(), 3, maxOutput, 2*time.Second, environmentPolicy, allowedEnvironment)
}

func waitFinished(t *testing.T, m *Manager, id string) PollResult {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result, err := m.Poll(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != "running" {
			return result
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("process did not finish")
	return PollResult{}
}

func TestRunCompletesShortCommandInForeground(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	m := newTestManager(t, "unrestricted", 1<<20)
	result, err := m.Run(StartRequest{Command: "printf hello"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if result.Mode != "completed" || result.Status != "succeeded" || result.Output != "hello" || result.SessionID != "" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(m.List()) != 0 {
		t.Fatal("foreground command should not retain a process session")
	}
}

func TestRunPromotesLongCommandToBackground(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	m := newTestManager(t, "unrestricted", 1<<20)
	result, err := m.Run(StartRequest{Command: "printf start; sleep 0.2; printf end"}, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if result.Mode != "background" || result.SessionID == "" {
		t.Fatalf("unexpected promoted result: %+v", result)
	}
	poll := waitFinished(t, m, result.SessionID)
	if poll.Status != "succeeded" || !strings.Contains(poll.Output, "end") {
		t.Fatalf("unexpected final result: %+v", poll)
	}
}

func TestDirectArgvEnvironmentAndBaseDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	m := newTestManager(t, "unrestricted", 1<<20)
	result, err := m.Run(StartRequest{Argv: []string{"sh", "-c", "printf '%s' \"$VALUE\""}, Environment: map[string]string{"VALUE": "ok"}}, time.Second)
	if err != nil || result.Output != "ok" {
		t.Fatalf("unexpected result: %+v, %v", result, err)
	}
}

func TestEnvironmentPolicies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	t.Setenv("CODEFORGE_TEST_SECRET", "host")

	inherit := newTestManagerWithEnvPolicy(t, "unrestricted", 1<<20, "inherit", nil)
	result, err := inherit.Run(StartRequest{Command: `printf '%s' "$CODEFORGE_TEST_SECRET"`}, time.Second)
	if err != nil || result.Output != "host" {
		t.Fatalf("inherit environment = %+v, %v", result, err)
	}

	clean := newTestManagerWithEnvPolicy(t, "unrestricted", 1<<20, "clean", nil)
	result, err = clean.Run(StartRequest{Command: `printf '%s|%s' "$CODEFORGE_TEST_SECRET" "$VALUE"`, Environment: map[string]string{"VALUE": "custom"}}, time.Second)
	if err != nil || result.Output != "|custom" {
		t.Fatalf("clean environment = %+v, %v", result, err)
	}

	allowed := map[string]struct{}{"CODEFORGE_TEST_SECRET": {}}
	allowlist := newTestManagerWithEnvPolicy(t, "unrestricted", 1<<20, "allowlist", allowed)
	result, err = allowlist.Run(StartRequest{Command: `printf '%s' "$CODEFORGE_TEST_SECRET"`}, time.Second)
	if err != nil || result.Output != "host" {
		t.Fatalf("allowlist environment = %+v, %v", result, err)
	}
	if got := allowlist.AllowedEnvironment(); len(got) != 1 || got[0] != "CODEFORGE_TEST_SECRET" {
		t.Fatalf("allowed environment = %#v", got)
	}
	if os.Getenv("CODEFORGE_TEST_SECRET") != "host" {
		t.Fatal("test environment unexpectedly changed")
	}
}

func TestWriteStdinTimeoutAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	m := newTestManager(t, "unrestricted", 1<<20)
	start, err := m.Start(StartRequest{Command: "cat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.WriteStdin(start.SessionID, "hello\n", true); err != nil {
		t.Fatal(err)
	}
	if got := waitFinished(t, m, start.SessionID); got.Output != "hello\n" {
		t.Fatalf("unexpected output: %+v", got)
	}

	timed, err := m.Start(StartRequest{Command: "sleep 2", TimeoutSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitFinished(t, m, timed.SessionID); got.Status != "timed_out" {
		t.Fatalf("unexpected timeout: %+v", got)
	}

	cancelled, err := m.Start(StartRequest{Command: "sleep 5"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(cancelled.SessionID); err != nil {
		t.Fatal(err)
	}
	if got := waitFinished(t, m, cancelled.SessionID); got.Status != "cancelled" {
		t.Fatalf("unexpected cancel: %+v", got)
	}
}

func TestOutputTruncationAllowlistAndValidation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	m := newTestManager(t, "unrestricted", 8)
	result, err := m.Run(StartRequest{Command: "printf 1234567890"}, time.Second)
	if err != nil || !result.Truncated || result.Output != "34567890" {
		t.Fatalf("unexpected truncation: %+v, %v", result, err)
	}

	allowed := newTestManager(t, "allowlist", 1<<20)
	if _, err := allowed.Start(StartRequest{Command: "printf bad"}); err == nil {
		t.Fatal("expected shell command rejection")
	}
	if _, err := allowed.Run(StartRequest{Argv: []string{"printf", "ok"}}, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := allowed.Start(StartRequest{}); err == nil {
		t.Fatal("expected command validation")
	}
}

func TestRejectsNegativeTimingAndInvalidEnvironment(t *testing.T) {
	m := newTestManager(t, "unrestricted", 1<<20)
	if _, err := m.Run(StartRequest{Command: "true"}, -time.Millisecond); err == nil {
		t.Fatal("expected negative foreground yield rejection")
	}
	if _, err := m.Start(StartRequest{Command: "true", TimeoutSeconds: -1}); err == nil {
		t.Fatal("expected negative timeout rejection")
	}
	if _, err := m.Start(StartRequest{Command: "true", Environment: map[string]string{"BAD-NAME": "x"}}); err == nil {
		t.Fatal("expected invalid environment name rejection")
	}
}

func TestNamedProcessReadinessWaitSignalAndRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process signaling")
	}
	m := newTestManager(t, "unrestricted", 1<<20)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port

	started, err := m.Start(StartRequest{
		Name: "web", Command: "printf ready; sleep 5", TimeoutSeconds: 10,
		Ready: &ReadyCondition{Log: "ready", Port: port, TimeoutSeconds: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if started.Name != "web" || !started.Ready || started.Restart != "no" {
		t.Fatalf("unexpected named readiness result: %+v", started)
	}
	if _, err := m.Start(StartRequest{Name: "web", Command: "sleep 1"}); err == nil {
		t.Fatal("expected duplicate retained process name rejection")
	}
	poll, err := m.Poll("web", 0)
	if err != nil || poll.SessionID != started.SessionID || !poll.Ready || poll.Generation != 1 {
		t.Fatalf("poll by name = %+v, %v", poll, err)
	}
	waited, err := m.Wait(context.Background(), "web", "pattern", "ready", 0, time.Second)
	if err != nil || !waited.Satisfied || waited.Poll.SessionID != started.SessionID {
		t.Fatalf("pattern wait = %+v, %v", waited, err)
	}

	restarted, err := m.Restart("web")
	if err != nil {
		t.Fatal(err)
	}
	if restarted.SessionID == started.SessionID || restarted.Name != "web" || !restarted.Ready {
		t.Fatalf("restart result = %+v", restarted)
	}
	if err := m.Signal("web", "SIGTERM"); err != nil {
		t.Fatal(err)
	}
	exited, err := m.Wait(context.Background(), "web", "exit", "", 0, time.Second)
	if err != nil || !exited.Satisfied || exited.Poll.Status == "running" {
		t.Fatalf("exit wait after signal = %+v, %v", exited, err)
	}
}

func TestAutomaticRestartPolicyIncrementsGeneration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	m := newTestManager(t, "unrestricted", 1<<20)
	started, err := m.Start(StartRequest{Name: "flaky", Command: "printf boom; exit 1", Restart: "on-failure", TimeoutSeconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	if started.Restart != "on-failure" {
		t.Fatalf("restart policy = %q", started.Restart)
	}
	deadline := time.Now().Add(time.Second)
	var poll PollResult
	for time.Now().Before(deadline) {
		poll, err = m.Poll("flaky", 0)
		if err != nil {
			t.Fatal(err)
		}
		if poll.Generation >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if poll.Generation < 2 {
		t.Fatalf("process did not restart: %+v", poll)
	}
	if err := m.Cancel("flaky"); err != nil {
		t.Fatal(err)
	}
	final := waitFinished(t, m, "flaky")
	if final.Status != "cancelled" {
		t.Fatalf("cancelled auto-restarting process = %+v", final)
	}
}
