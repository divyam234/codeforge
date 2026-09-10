package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/divyam234/codeforge/internal/config"
	"github.com/divyam234/codeforge/internal/mcp"
	codeforgeoauth "github.com/divyam234/codeforge/internal/oauth"
	proc "github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/skills"
	"github.com/divyam234/codeforge/internal/storage"
	"github.com/divyam234/codeforge/internal/tools"
)

var version = "0.6.4"

const serverInstructions = "Use CodeForge for workspace-scoped software engineering. Browser capabilities are first-class tools: use browser_read for inspection, browser_action for ordinary interaction, and browser_admin only for destructive cleanup. Select each browser operation with its action enum; a typical flow is browser_read action=status, browser_action action=start, browser_action action=tab_create, browser_action action=goto, browser_read action=snapshot, then browser_action action=click or type. For substantial work or cwd changes, call workspace to inspect operational and Git state, then instructions to load applicable AGENTS.md files. Use find for unknown paths, search for text, read for exact paths, ast_grep for syntax, and ast_edit for structural rewrites. Use plan and todo for workflow state and lsp_inspect for language diagnostics. Read small files completely, reuse unchanged hashline snapshots, and batch anchored changes with edit. Use write for file creation or complete replacement and bash for ordinary finite commands. For retained processes, job_status can poll, list, or wait for readiness/exit/output patterns; job_control can start named services with readiness and restart policies, write stdin, signal the process tree, restart, cancel, or forget them. Validate changes before finishing substantial work."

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
	camofox, err := tools.NewCamofoxClient(tools.CamofoxClientConfig{
		URL: cfg.CamofoxURL, AccessKey: cfg.CamofoxAccessKey, APIKey: cfg.CamofoxAPIKey, AdminKey: cfg.CamofoxAdminKey,
		UserID: cfg.CamofoxUserID, SessionKey: cfg.CamofoxSessionKey, Timeout: cfg.CamofoxTimeout,
	})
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
		cfg.EnvironmentPolicy,
		cfg.AllowedEnvironment,
	)
	ripgrepPath, _ := exec.LookPath("rg")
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
		serverInstructions,
		logger,
	)
	if err := server.SetAnnotationProfile(cfg.AnnotationProfile); err != nil {
		logger.Error("annotation profile error", "error", err)
		return 2
	}
	if err := skills.Register(server, cfg.SkillsDir); err != nil {
		logger.Error("skills registration error", "error", err)
		return 2
	}
	if !cfg.OAuthEnabled() {
		server.SetAPIKey(cfg.APIKey)
	}
	(&tools.Registry{
		Root: cfg.WorkspaceRoot, RipgrepPath: ripgrepPath, MaxFileBytes: cfg.MaxFileBytes, MaxSearchResults: cfg.MaxSearchResults,
		MaxTreeEntries: cfg.MaxTreeEntries, AllowDelete: cfg.AllowDelete, Store: store, Processes: processes, ForegroundYield: cfg.ForegroundYield,
		Camofox: camofox,
	}).Register(server)
	server.SetReadinessCheck(func(ctx context.Context) error {
		if err := store.Ping(ctx); err != nil {
			return fmt.Errorf("state database: %w", err)
		}
		if selfTest := server.SelfTest(); !selfTest.OK {
			return fmt.Errorf("MCP self-test failed")
		}
		return nil
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	handler := server.HTTPHandler()
	authMode := "none"
	if cfg.OAuthEnabled() {
		oauthServer, err := codeforgeoauth.New(codeforgeoauth.Config{
			PublicURL: cfg.PublicURL, Password: cfg.APIKey, StateDir: cfg.StateDir, Logger: logger,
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

	logger.Info("CodeForge starting", "transport", "http", "http_address", cfg.HTTPAddress, "http_auth", authMode, "workspace_root", cfg.WorkspaceRoot, "state_dir", cfg.StateDir, "annotation_profile", cfg.AnnotationProfile, "version", version)

	if err := server.RunHTTP(ctx, cfg.HTTPAddress, handler); err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		logger.Error("MCP HTTP server failed", "error", err, "address", cfg.HTTPAddress)
		return 1
	}
	return 0
}
