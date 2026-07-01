package lsp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Request struct {
	Action  string `json:"action"`
	CWD     string `json:"-"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Symbol  string `json:"symbol,omitempty"`
	Query   string `json:"query,omitempty"`
	NewName string `json:"new_name,omitempty"`
	Apply   bool   `json:"apply,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
	Payload string `json:"payload,omitempty"`
}

type Result struct {
	Action       string       `json:"action"`
	CWD          string       `json:"cwd"`
	File         string       `json:"file,omitempty"`
	Success      bool         `json:"success"`
	Mutated      bool         `json:"mutated"`
	Servers      []ServerInfo `json:"servers,omitempty"`
	Diagnostics  []Diagnostic `json:"diagnostics,omitempty"`
	Output       string       `json:"output,omitempty"`
	Capabilities []string     `json:"capabilities,omitempty"`
	Message      string       `json:"message,omitempty"`
}

type ServerInfo struct {
	Name      string   `json:"name"`
	Command   string   `json:"command"`
	Available bool     `json:"available"`
	FileTypes []string `json:"file_types"`
}

type Diagnostic struct {
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
	Severity string `json:"severity,omitempty"`
	Message  string `json:"message"`
	Source   string `json:"source"`
}

func Run(req Request) (Result, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		return Result{}, errors.New("lsp action is required")
	}
	if req.CWD == "" {
		return Result{}, errors.New("lsp cwd is required")
	}
	result := Result{Action: action, CWD: req.CWD, File: filepath.ToSlash(req.File)}
	switch action {
	case "status":
		result.Success = true
		result.Servers = detectServers(req.CWD)
		return result, nil
	case "capabilities":
		result.Success = true
		result.Servers = detectServers(req.CWD)
		result.Capabilities = []string{"status", "capabilities", "diagnostics"}
		return result, nil
	case "diagnostics":
		diags, output, err := diagnostics(req)
		result.Diagnostics = diags
		result.Output = output
		result.Success = err == nil && len(diags) == 0
		if err != nil && len(diags) == 0 {
			result.Message = err.Error()
		}
		return result, nil
	case "definition", "type_definition", "implementation", "references", "hover", "symbols", "rename", "rename_file", "code_actions", "reload", "request":
		result.Success = false
		result.Message = "action requires a persistent JSON-RPC language-server client; only status, capabilities, and diagnostics are implemented"
		return result, nil
	default:
		return Result{}, fmt.Errorf("unsupported lsp action %q", action)
	}
}

func detectServers(cwd string) []ServerInfo {
	servers := []ServerInfo{
		{Name: "gopls", Command: "gopls", FileTypes: []string{".go"}},
		{Name: "typescript", Command: "tsc", FileTypes: []string{".ts", ".tsx", ".js", ".jsx"}},
		{Name: "rust", Command: "cargo", FileTypes: []string{".rs"}},
		{Name: "pyright", Command: "pyright", FileTypes: []string{".py"}},
		{Name: "ruff", Command: "ruff", FileTypes: []string{".py"}},
	}
	for i := range servers {
		_, err := exec.LookPath(servers[i].Command)
		servers[i].Available = err == nil
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	return servers
}

func diagnostics(req Request) ([]Diagnostic, string, error) {
	if strings.TrimSpace(req.File) != "" {
		abs := filepath.Join(req.CWD, filepath.Clean(req.File))
		if _, err := os.Stat(abs); err != nil {
			return nil, "", err
		}
	}
	timeout := time.Duration(req.Timeout) * time.Millisecond
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if timeout > 60*time.Second {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch projectKind(req.CWD, req.File) {
	case "go":
		if _, err := exec.LookPath("go"); err != nil {
			return nil, "", errors.New("go executable not found")
		}
		out, err := run(ctx, req.CWD, "go", "test", "./...")
		return parseGenericDiagnostics(out, "go"), out, err
	case "typescript":
		if _, err := exec.LookPath("tsc"); err != nil {
			return nil, "", errors.New("tsc executable not found")
		}
		out, err := run(ctx, req.CWD, "tsc", "--noEmit", "--pretty", "false")
		return parseGenericDiagnostics(out, "tsc"), out, err
	case "rust":
		if _, err := exec.LookPath("cargo"); err != nil {
			return nil, "", errors.New("cargo executable not found")
		}
		out, err := run(ctx, req.CWD, "cargo", "check", "--message-format", "short")
		return parseGenericDiagnostics(out, "cargo"), out, err
	case "python":
		if _, err := exec.LookPath("pyright"); err == nil {
			out, runErr := run(ctx, req.CWD, "pyright", "--outputjson")
			return parseGenericDiagnostics(out, "pyright"), out, runErr
		}
		if _, err := exec.LookPath("ruff"); err == nil {
			out, runErr := run(ctx, req.CWD, "ruff", "check", ".")
			return parseGenericDiagnostics(out, "ruff"), out, runErr
		}
		return nil, "", errors.New("pyright or ruff executable not found")
	default:
		return nil, "", errors.New("no diagnostics backend detected for cwd/file")
	}
}

func projectKind(cwd, file string) string {
	ext := strings.ToLower(filepath.Ext(file))
	switch ext {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".js", ".jsx":
		return "typescript"
	case ".rs":
		return "rust"
	case ".py":
		return "python"
	}
	if exists(filepath.Join(cwd, "go.mod")) {
		return "go"
	}
	if exists(filepath.Join(cwd, "tsconfig.json")) || exists(filepath.Join(cwd, "package.json")) {
		return "typescript"
	}
	if exists(filepath.Join(cwd, "Cargo.toml")) {
		return "rust"
	}
	if exists(filepath.Join(cwd, "pyproject.toml")) || exists(filepath.Join(cwd, "requirements.txt")) {
		return "python"
	}
	return ""
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func run(ctx context.Context, cwd, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = cwd
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func parseGenericDiagnostics(output, source string) []Diagnostic {
	var diags []Diagnostic
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.Contains(strings.ToLower(line), "error") || strings.Contains(strings.ToLower(line), "warning") || strings.Contains(line, ":") {
			diags = append(diags, Diagnostic{Message: line, Source: source, Severity: severity(line)})
		}
	}
	return diags
}

func severity(line string) string {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "warning") {
		return "warning"
	}
	if strings.Contains(lower, "error") || strings.Contains(lower, "failed") {
		return "error"
	}
	return "info"
}
