package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/divyam234/codeforge-mcp/internal/config"
	"github.com/divyam234/codeforge-mcp/internal/mcp"
	proc "github.com/divyam234/codeforge-mcp/internal/process"
	"github.com/divyam234/codeforge-mcp/internal/storage"
	"github.com/divyam234/codeforge-mcp/internal/tools"
)

var version = "0.6.4"

func main() {
	if versionRequested(os.Args[1:]) {
		fmt.Println(version)
		return
	}
	os.Exit(run())
}

func versionRequested(args []string) bool {
	return len(args) == 1 && (args[0] == "--version" || args[0] == "version")
}

func run() int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("configuration error", "error", err)
		return 2
	}

	processes := proc.NewManager(
		cfg.WorkspaceRoot,
		cfg.CommandPolicy,
		cfg.AllowedCommands,
		cfg.Shell,
		cfg.MaxConcurrentProcess,
		cfg.MaxProcessOutput,
		cfg.DefaultProcessTimeout,
	)
	store, err := storage.Open(cfg.StateDir)
	if err != nil {
		logger.Error("storage error", "error", err)
		return 2
	}
	defer store.Close()
	if _, err := store.TouchWorkspace(context.Background(), cfg.WorkspaceRoot); err != nil {
		logger.Error("workspace storage error", "error", err)
		return 2
	}

	server := mcp.NewServer(
		"CodeForge MCP",
		version,
		"Act as the coding agent. For substantial work or cwd/repo changes, start with workspace action=bootstrap to load AGENTS.md and skill summaries. Use plan op=start for risky work, approve/build before mutations, read/find/search to inspect, edit with hashline anchors, write for new files or full rewrites, bash for commands, and job only for retained background work. Prefer explicit cwd outside the default workspace root. Finish after validation and review.",
		logger,
	)
	server.SetAPIKey(cfg.APIKey)
	(&tools.Registry{
		Root: cfg.WorkspaceRoot, MaxFileBytes: cfg.MaxFileBytes, MaxSearchResults: cfg.MaxSearchResults,
		MaxTreeEntries: cfg.MaxTreeEntries, AllowDelete: cfg.AllowDelete, Store: store, Processes: processes, ForegroundYield: cfg.ForegroundYield,
	}).Register(server)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("CodeForge MCP starting", "transport", "http", "http_address", cfg.HTTPAddress, "http_auth", cfg.APIKey != "", "workspace_root", cfg.WorkspaceRoot, "state_dir", cfg.StateDir, "version", version)

	if err := server.RunHTTP(ctx, cfg.HTTPAddress); err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		logger.Error("MCP HTTP server failed", "error", err, "address", cfg.HTTPAddress)
		return 1
	}
	return 0
}
