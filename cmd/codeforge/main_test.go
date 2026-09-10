package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestVersionRequested(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"version"}} {
		if !versionRequested(args) {
			t.Fatalf("versionRequested(%q) = false", args)
		}
	}
	for _, args := range [][]string{nil, {}, {"--help"}, {"--version", "extra"}} {
		if versionRequested(args) {
			t.Fatalf("versionRequested(%q) = true", args)
		}
	}
}

func TestLoggerCanBeDirectedToStderr(t *testing.T) {
	var stderr bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&stderr, nil))
	logger.Info("stderr-safe")
	if !strings.Contains(stderr.String(), "stderr-safe") {
		t.Fatalf("logger did not write to the configured stderr sink: %q", stderr.String())
	}
}

func TestServerInstructionsExplainGroupedBrowserTools(t *testing.T) {
	for _, text := range []string{
		"Browser capabilities are first-class tools",
		"browser_read",
		"browser_action",
		"browser_admin",
		"action=tab_create",
	} {
		if !strings.Contains(serverInstructions, text) {
			t.Errorf("server instructions do not contain %q", text)
		}
	}
}
