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
	t.Setenv("CODEFORGE_CAMOFOX_ACCESS_KEY", "access-key")
	t.Setenv("CODEFORGE_CAMOFOX_API_KEY", "camofox-api-key")
	t.Setenv("CODEFORGE_CAMOFOX_ADMIN_KEY", "admin-key")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkspaceRoot != root || cfg.StateDir != stateDir || cfg.CommandPolicy != "unrestricted" || !cfg.AllowDelete {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.EnvironmentPolicy != "inherit" {
		t.Fatalf("unexpected environment policy: %q", cfg.EnvironmentPolicy)
	}
	if cfg.AnnotationProfile != "sandbox-open" {
		t.Fatalf("unexpected annotation profile: %q", cfg.AnnotationProfile)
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
	if cfg.CamofoxAccessKey != "access-key" || cfg.CamofoxAPIKey != "camofox-api-key" || cfg.CamofoxAdminKey != "admin-key" {
		t.Fatalf("unexpected CamoFox auth config: access=%q api=%q admin=%q", cfg.CamofoxAccessKey, cfg.CamofoxAPIKey, cfg.CamofoxAdminKey)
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

func TestLoadRejectsUnknownEnvironmentPolicy(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("CODEFORGE_ENV_POLICY", "magic")
	if _, err := Load(); err == nil {
		t.Fatal("expected environment policy error")
	}
}

func TestLoadRejectsUnknownAnnotationProfile(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("CODEFORGE_ANNOTATION_PROFILE", "magic")
	if _, err := Load(); err == nil {
		t.Fatal("expected annotation profile error")
	}
}

func TestLoadEnvironmentPolicyAndSkillsDirectory(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	skillsDir := t.TempDir()
	t.Setenv("CODEFORGE_SKILLS_DIR", skillsDir)
	t.Setenv("CODEFORGE_ENV_POLICY", "allowlist")
	t.Setenv("CODEFORGE_ENV_ALLOWLIST", "HOME,PATH")
	t.Setenv("CODEFORGE_ANNOTATION_PROFILE", "accurate")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SkillsDir != skillsDir || cfg.EnvironmentPolicy != "allowlist" || cfg.AnnotationProfile != "accurate" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if _, ok := cfg.AllowedEnvironment["HOME"]; !ok {
		t.Fatalf("HOME missing from environment allowlist: %#v", cfg.AllowedEnvironment)
	}
	if _, ok := cfg.AllowedEnvironment["PATH"]; !ok {
		t.Fatalf("PATH missing from environment allowlist: %#v", cfg.AllowedEnvironment)
	}
}

func TestLoadRejectsMalformedConfiguredValues(t *testing.T) {
	for _, tc := range []struct {
		key   string
		value string
	}{
		{"CODEFORGE_ALLOW_DELETE", "maybe"},
		{"CODEFORGE_MAX_SEARCH_RESULTS", "abc"},
		{"CODEFORGE_MAX_TREE_ENTRIES", "0"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err == nil {
				t.Fatalf("expected %s validation error", tc.key)
			}
		})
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
	t.Setenv("CODEFORGE_API_KEY", "login-password")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OAuthEnabled() || cfg.PublicURL != "https://codeforge.example.com" {
		t.Fatalf("unexpected OAuth config: %+v", cfg)
	}
}

func TestLoadRejectsOAuthWithoutAPIKey(t *testing.T) {
	t.Setenv("CODEFORGE_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("CODEFORGE_PUBLIC_URL", "https://codeforge.example.com")
	t.Setenv("CODEFORGE_API_KEY", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected OAuth API key error")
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
