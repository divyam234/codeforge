package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/divyam234/codeforge/internal/config"
	"github.com/divyam234/codeforge/internal/mcp"
	codeforgeoauth "github.com/divyam234/codeforge/internal/oauth"
	proc "github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/storage"
	"github.com/divyam234/codeforge/internal/tools"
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
	camofox, err := tools.NewCamofoxClient(cfg.CamofoxURL, cfg.CamofoxAPIKey, cfg.CamofoxUserID, cfg.CamofoxSessionKey, cfg.CamofoxTimeout)
	if err != nil {
		logger.Error("CamoFox configuration error", "error", err)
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
		"CodeForge",
		version,
		"Use CodeForge for workspace-scoped software engineering. For substantial work or cwd changes, call workspace to inspect operational state and instructions to load applicable AGENTS.md files. Use find for unknown paths, search for text, ast_grep for syntax, read for an exact path, and publish_image when the model needs to view a local image. Before changing an existing file, call read mode=hashline, then edit with that snapshot and its line hashes; use write only for new files or intentional full replacement. Use bash for normal commands and job only to poll or control retained background work. For browser work, call browser_snapshot before interacting, prefer stable element refs with browser_act, and use browser_evaluate only when snapshot-based actions are insufficient. For risky work use plan start, approve, then build. Validate changes before finishing substantial work.",
		logger,
	)
	if !cfg.OAuthEnabled() {
		server.SetAPIKey(cfg.APIKey)
	}
	(&tools.Registry{
		Root: cfg.WorkspaceRoot, MaxFileBytes: cfg.MaxFileBytes, MaxSearchResults: cfg.MaxSearchResults,
		MaxTreeEntries: cfg.MaxTreeEntries, AllowDelete: cfg.AllowDelete, Store: store, Processes: processes, ForegroundYield: cfg.ForegroundYield,
		Camofox: camofox,
	}).Register(server)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	handler := server.HTTPHandler()
	authMode := "none"
	if cfg.OAuthEnabled() {
		oauthServer, err := codeforgeoauth.New(codeforgeoauth.Config{
			PublicURL: cfg.PublicURL, RedirectURI: cfg.OAuthRedirectURI, ClientID: cfg.OAuthClientID,
			Password: cfg.APIKey, StateDir: cfg.StateDir, Logger: logger,
		})
		if err != nil {
			logger.Error("OAuth configuration error", "error", err)
			return 2
		}
		handler = oauthServer.Handler(handler)
		authMode = "oauth"
	} else if cfg.APIKey != "" {
		authMode = "api_key"
	}

	logger.Info("CodeForge starting", "transport", "http", "http_address", cfg.HTTPAddress, "http_auth", authMode, "workspace_root", cfg.WorkspaceRoot, "state_dir", cfg.StateDir, "version", version)

	if err := server.RunHTTP(ctx, cfg.HTTPAddress, handler); err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		logger.Error("MCP HTTP server failed", "error", err, "address", cfg.HTTPAddress)
		return 1
	}
	return 0
}
