package config

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestLoadStdioConfiguration(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", root)
	stateDir := t.TempDir()
	t.Setenv("CODEFORGE_STATE_DIR", stateDir)
	t.Setenv("CODEFORGE_COMMAND_POLICY", "unrestricted")
	t.Setenv("CODEFORGE_FOREGROUND_YIELD_MS", "2500")
	t.Setenv("CODEFORGE_API_KEY", "test-key")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkspaceRoot != root || cfg.StateDir != stateDir || cfg.CommandPolicy != "unrestricted" || !cfg.AllowDelete {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.ForegroundYield != 2500*time.Millisecond {
		t.Fatalf("unexpected foreground yield: %v", cfg.ForegroundYield)
	}
	if cfg.APIKey != "test-key" {
		t.Fatalf("unexpected API key: %q", cfg.APIKey)
	}
	if cfg.CamofoxTimeout != 60*time.Second {
		t.Fatalf("unexpected CamoFox timeout: %v", cfg.CamofoxTimeout)
	}
	if runtime.GOOS != "windows" && cfg.Shell == "" {
		t.Fatal("default shell missing")
	}
}

func TestLoadRejectsUnknownCommandPolicy(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("CODEFORGE_COMMAND_POLICY", "magic")
	if _, err := Load(); err == nil {
		t.Fatal("expected policy error")
	}
}

func TestLoadRejectsExcessiveForegroundYield(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("CODEFORGE_FOREGROUND_YIELD_MS", "30001")
	if _, err := Load(); err == nil {
		t.Fatal("expected foreground yield error")
	}
}

func TestLoadOAuthConfiguration(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("CODEFORGE_STATE_DIR", t.TempDir())
	t.Setenv("CODEFORGE_PUBLIC_URL", "https://codeforge.example.com/")
	t.Setenv("CODEFORGE_OAUTH_REDIRECT_URI", "https://chatgpt.com/connector/oauth/example")
	t.Setenv("CODEFORGE_OAUTH_CLIENT_ID", "chatgpt-test")
	t.Setenv("CODEFORGE_API_KEY", "login-password")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OAuthEnabled() || cfg.PublicURL != "https://codeforge.example.com" || cfg.OAuthClientID != "chatgpt-test" {
		t.Fatalf("unexpected OAuth config: %+v", cfg)
	}
}

func TestLoadRejectsPartialOAuthConfiguration(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("CODEFORGE_PUBLIC_URL", "https://codeforge.example.com")
	t.Setenv("CODEFORGE_OAUTH_REDIRECT_URI", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected partial OAuth configuration error")
	}
}

func TestLoadDerivesGlobalDefaultStateDirectory(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", root)
	t.Setenv("CODEFORGE_STATE_DIR", "")
	t.Setenv("XDG_STATE_HOME", home)
	first, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	second, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	otherRoot := t.TempDir()
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", otherRoot)
	third, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "codeforge")
	if first.StateDir != want || second.StateDir != want || third.StateDir != want {
		t.Fatalf("unexpected derived state directory: %q %q %q, want %q", first.StateDir, second.StateDir, third.StateDir, want)
	}
}
