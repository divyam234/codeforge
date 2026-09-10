package config

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	WorkspaceRoot         string
	StateDir              string
	CommandPolicy         string
	AllowedCommands       map[string]struct{}
	EnvironmentPolicy     string
	AllowedEnvironment    map[string]struct{}
	AnnotationProfile     string
	Shell                 string
	AllowDelete           bool
	MaxFileBytes          int64
	MaxSearchResults      int
	MaxTreeEntries        int
	MaxConcurrentProcess  int
	MaxProcessOutput      int
	DefaultProcessTimeout time.Duration
	ForegroundYield       time.Duration
	HTTPAddress           string
	APIKey                string
	PublicURL             string
	SkillsDir             string
	CamofoxURL            string
	CamofoxAccessKey      string
	CamofoxAPIKey         string
	CamofoxAdminKey       string
	CamofoxUserID         string
	CamofoxSessionKey     string
	CamofoxTimeout        time.Duration
}

func Load() (Config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return Config{}, fmt.Errorf("get current directory: %w", err)
	}
	root := env("CODEFORGE_WORKSPACE_ROOT", cwd)
	root, err = filepath.Abs(root)
	if err != nil {
		return Config{}, fmt.Errorf("resolve workspace root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return Config{}, fmt.Errorf("resolve workspace root symlinks: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return Config{}, fmt.Errorf("workspace root: %w", err)
	}
	if !info.IsDir() {
		return Config{}, errors.New("CODEFORGE_WORKSPACE_ROOT must be a directory")
	}

	policy := strings.ToLower(env("CODEFORGE_COMMAND_POLICY", "unrestricted"))
	if policy != "unrestricted" && policy != "allowlist" {
		return Config{}, errors.New("CODEFORGE_COMMAND_POLICY must be unrestricted or allowlist")
	}
	environmentPolicy := strings.ToLower(env("CODEFORGE_ENV_POLICY", "inherit"))
	if environmentPolicy != "inherit" && environmentPolicy != "clean" && environmentPolicy != "allowlist" {
		return Config{}, errors.New("CODEFORGE_ENV_POLICY must be inherit, clean, or allowlist")
	}
	annotationProfile := strings.ToLower(env("CODEFORGE_ANNOTATION_PROFILE", "sandbox-open"))
	if annotationProfile != "sandbox-open" && annotationProfile != "accurate" {
		return Config{}, errors.New("CODEFORGE_ANNOTATION_PROFILE must be sandbox-open or accurate")
	}

	yieldMS, err := envIntStrict("CODEFORGE_FOREGROUND_YIELD_MS", 10_000)
	if err != nil {
		return Config{}, err
	}
	if yieldMS > 30_000 {
		return Config{}, errors.New("CODEFORGE_FOREGROUND_YIELD_MS cannot exceed 30000")
	}
	allowDelete, err := envBoolStrict("CODEFORGE_ALLOW_DELETE", true)
	if err != nil {
		return Config{}, err
	}
	maxFileBytes, err := envIntStrict("CODEFORGE_MAX_FILE_BYTES", 4<<20)
	if err != nil {
		return Config{}, err
	}
	maxSearchResults, err := envIntStrict("CODEFORGE_MAX_SEARCH_RESULTS", 300)
	if err != nil {
		return Config{}, err
	}
	maxTreeEntries, err := envIntStrict("CODEFORGE_MAX_TREE_ENTRIES", 3000)
	if err != nil {
		return Config{}, err
	}
	maxConcurrentProcess, err := envIntStrict("CODEFORGE_MAX_CONCURRENT_PROCESSES", 4)
	if err != nil {
		return Config{}, err
	}
	maxProcessOutput, err := envIntStrict("CODEFORGE_MAX_PROCESS_OUTPUT_BYTES", 8<<20)
	if err != nil {
		return Config{}, err
	}
	processTimeoutSeconds, err := envIntStrict("CODEFORGE_PROCESS_TIMEOUT_SECONDS", 600)
	if err != nil {
		return Config{}, err
	}
	camofoxTimeoutSeconds, err := envIntStrict("CODEFORGE_CAMOFOX_TIMEOUT_SECONDS", 60)
	if err != nil {
		return Config{}, err
	}

	stateDir := strings.TrimSpace(os.Getenv("CODEFORGE_STATE_DIR"))
	if stateDir == "" {
		stateDir, err = defaultStateDir()
		if err != nil {
			return Config{}, err
		}
	} else {
		stateDir, err = filepath.Abs(stateDir)
		if err != nil {
			return Config{}, fmt.Errorf("resolve state directory: %w", err)
		}
	}

	skillsDir, err := optionalDirectory("CODEFORGE_SKILLS_DIR")
	if err != nil {
		return Config{}, err
	}

	publicURL := strings.TrimRight(strings.TrimSpace(os.Getenv("CODEFORGE_PUBLIC_URL")), "/")
	apiKey := strings.TrimSpace(os.Getenv("CODEFORGE_API_KEY"))
	if publicURL != "" && apiKey == "" {
		return Config{}, errors.New("CODEFORGE_API_KEY is required as the OAuth login password")
	}

	return Config{
		WorkspaceRoot:         root,
		StateDir:              stateDir,
		CommandPolicy:         policy,
		AllowedCommands:       commandSet(env("CODEFORGE_ALLOWED_COMMANDS", "go,git,rg,gofmt,goimports,golangci-lint,staticcheck,make,just,cargo,rustc,npm,npx,pnpm,yarn,node,python,python3,pytest")),
		EnvironmentPolicy:     environmentPolicy,
		AllowedEnvironment:    commandSet(env("CODEFORGE_ENV_ALLOWLIST", "PATH,HOME,USER,LOGNAME,SHELL,TMPDIR,TEMP,TMP,LANG,LC_ALL")),
		AnnotationProfile:     annotationProfile,
		Shell:                 env("CODEFORGE_SHELL", defaultShell()),
		AllowDelete:           allowDelete,
		MaxFileBytes:          int64(maxFileBytes),
		MaxSearchResults:      maxSearchResults,
		MaxTreeEntries:        maxTreeEntries,
		MaxConcurrentProcess:  maxConcurrentProcess,
		MaxProcessOutput:      maxProcessOutput,
		DefaultProcessTimeout: time.Duration(processTimeoutSeconds) * time.Second,
		ForegroundYield:       time.Duration(yieldMS) * time.Millisecond,
		HTTPAddress:           env("CODEFORGE_HTTP_ADDRESS", ":8080"),
		APIKey:                apiKey,
		PublicURL:             publicURL,
		SkillsDir:             skillsDir,
		CamofoxURL:            env("CODEFORGE_CAMOFOX_URL", "http://localhost:9377"),
		CamofoxAccessKey:      strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_ACCESS_KEY")),
		CamofoxAPIKey:         strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_API_KEY")),
		CamofoxAdminKey:       strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_ADMIN_KEY")),
		CamofoxUserID:         env("CODEFORGE_CAMOFOX_USER_ID", "codeforge"),
		CamofoxSessionKey:     env("CODEFORGE_CAMOFOX_SESSION_KEY", "default"),
		CamofoxTimeout:        time.Duration(camofoxTimeoutSeconds) * time.Second,
	}, nil
}

func (c Config) OAuthEnabled() bool {
	return c.PublicURL != ""
}

func defaultShell() string {
	if runtime.GOOS == "windows" {
		return "cmd.exe"
	}
	if shell, err := exec.LookPath("bash"); err == nil {
		return shell
	}
	if shell, err := exec.LookPath("sh"); err == nil {
		return shell
	}
	return "/bin/bash"
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envBoolStrict(key string, fallback bool) (bool, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", key, err)
	}
	return parsed, nil
}

func envIntStrict(key string, fallback int) (int, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a positive integer: %w", key, err)
	}
	if parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return parsed, nil
}

func optionalDirectory(key string) (string, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return "", nil
	}
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", key, err)
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve %s symlinks: %w", key, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%s: %w", key, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s must be a directory", key)
	}
	return abs, nil
}

func splitCSV(value string) []string {
	var result []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			result = append(result, item)
		}
	}
	return result
}

func commandSet(value string) map[string]struct{} {
	result := make(map[string]struct{})
	for _, command := range splitCSV(value) {
		result[command] = struct{}{}
	}
	return result
}

func defaultStateDir() (string, error) {
	if base := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); base != "" {
		return filepath.Join(base, "codeforge"), nil
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "codeforge"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve default state directory: %w", err)
	}
	return filepath.Join(base, "codeforge", "state"), nil
}
