package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/divyam234/codeforge/internal/workspace"
)

var permanentSearchExcludes = []string{
	"**/.git/**", "**/.hg/**", "**/.svn/**", "**/node_modules/**",
	"**/target/**", "**/dist/**", "**/build/**", "**/.idea/**",
}

type ripgrepText struct {
	Text  string `json:"text"`
	Bytes string `json:"bytes"`
}

type ripgrepEvent struct {
	Type string `json:"type"`
	Data struct {
		Path       ripgrepText `json:"path"`
		Lines      ripgrepText `json:"lines"`
		LineNumber int         `json:"line_number"`
		Submatches []struct {
			Start int `json:"start"`
		} `json:"submatches"`
	} `json:"data"`
}

func (r *Registry) searchRipgrep(ctx context.Context, ws *workspace.Workspace, input SearchInput) ([]workspace.SearchMatch, bool, error) {
	cwd, target, err := r.ripgrepScope(ws, input.Path)
	if err != nil {
		return nil, false, err
	}
	limit := boundedSearchLimit(input.MaxResults, r.MaxSearchResults)
	args := ripgrepSearchArgs(input, r.MaxFileBytes, target)
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, r.RipgrepPath, args...)
	cmd.Dir = cwd
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	matches, truncated, parseErr := parseRipgrepMatches(stdout, limit, r.MaxFileBytes, globPathFilter(input.Glob))
	if truncated || parseErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if parseErr != nil {
		return nil, false, parseErr
	}
	if truncated {
		return matches, true, nil
	}
	if waitErr != nil && !isNoMatchesExit(waitErr) {
		return nil, false, ripgrepCommandError(waitErr, stderr.String())
	}
	return matches, false, nil
}

func (r *Registry) findRipgrep(ctx context.Context, ws *workspace.Workspace, input FindInput) ([]string, bool, error) {
	cwd, target, err := r.ripgrepScope(ws, input.Path)
	if err != nil {
		return nil, false, err
	}
	limit := boundedSearchLimit(input.MaxResults, r.MaxSearchResults)
	args := ripgrepFindArgs(input, target)
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, r.RipgrepPath, args...)
	cmd.Dir = cwd
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	paths, truncated, parseErr := parseNullPaths(stdout, limit, globPathFilter(input.Pattern))
	if truncated || parseErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if parseErr != nil {
		return nil, false, parseErr
	}
	if truncated {
		sort.Strings(paths)
		return paths, true, nil
	}
	if waitErr != nil && !isNoMatchesExit(waitErr) {
		return nil, false, ripgrepCommandError(waitErr, stderr.String())
	}
	sort.Strings(paths)
	return paths, false, nil
}

func (r *Registry) ripgrepScope(ws *workspace.Workspace, path string) (string, string, error) {
	if strings.TrimSpace(path) == "" {
		path = "."
	}
	abs, outside, err := r.resolveReadPath(ws, path)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", err
	}
	if !outside {
		return ws.Root, filepath.Clean(path), nil
	}
	if info.IsDir() {
		return abs, ".", nil
	}
	return filepath.Dir(abs), filepath.Base(abs), nil
}

func ripgrepSearchArgs(input SearchInput, maxFileBytes int64, target string) []string {
	args := []string{"--json", "--column", "--max-filesize", strconv.FormatInt(maxFileBytes, 10)}
	if !input.Regex {
		args = append(args, "--fixed-strings")
	}
	if input.CaseSensitive {
		args = append(args, "--case-sensitive")
	} else {
		args = append(args, "--ignore-case")
	}
	if input.Word {
		args = append(args, "--word-regexp")
	}
	args = appendRipgrepFilters(args, input.ExcludeGlobs, input.IncludeHidden, input.IncludeIgnored)
	return append(args, "--", input.Query, target)
}

func ripgrepFindArgs(input FindInput, target string) []string {
	args := []string{"--files", "--null"}
	args = appendRipgrepFilters(args, input.ExcludeGlobs, input.IncludeHidden, input.IncludeIgnored)
	return append(args, "--", target)
}

func appendRipgrepFilters(args []string, excludeGlobs []string, includeHidden, includeIgnored bool) []string {
	if includeHidden {
		args = append(args, "--hidden")
	}
	if includeIgnored {
		args = append(args, "--no-ignore")
	}
	for _, glob := range append(append([]string(nil), permanentSearchExcludes...), excludeGlobs...) {
		if strings.TrimSpace(glob) != "" {
			args = append(args, "--glob", "!"+strings.TrimPrefix(glob, "!"))
		}
	}
	return args
}

func parseRipgrepMatches(reader io.Reader, limit int, maxFileBytes int64, include func(string) (bool, error)) ([]workspace.SearchMatch, bool, error) {
	scanner := bufio.NewScanner(reader)
	maxToken := int(maxFileBytes*2 + 64*1024)
	if maxToken < 64*1024 {
		maxToken = 64 * 1024
	}
	scanner.Buffer(make([]byte, 64*1024), maxToken)
	matches := make([]workspace.SearchMatch, 0, min(limit+1, 64))
	for scanner.Scan() {
		var event ripgrepEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return nil, false, fmt.Errorf("parse ripgrep JSON: %w", err)
		}
		if event.Type != "match" || len(event.Data.Submatches) == 0 {
			continue
		}
		path, err := decodeRipgrepText(event.Data.Path)
		if err != nil {
			return nil, false, fmt.Errorf("decode ripgrep path: %w", err)
		}
		line, err := decodeRipgrepText(event.Data.Lines)
		if err != nil {
			return nil, false, fmt.Errorf("decode ripgrep line: %w", err)
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if !utf8.ValidString(path) || !utf8.ValidString(line) || strings.ContainsRune(line, '\x00') {
			continue
		}
		path = cleanRipgrepPath(path)
		if include != nil {
			matched, err := include(path)
			if err != nil {
				return nil, false, err
			}
			if !matched {
				continue
			}
		}
		matches = append(matches, workspace.SearchMatch{
			Path: path, Line: event.Data.LineNumber, Column: event.Data.Submatches[0].Start + 1,
			LineHash: workspace.LineHash(line), Preview: trimSearchPreview(line, 500),
		})
		if len(matches) > limit {
			return matches[:limit], true, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, false, fmt.Errorf("read ripgrep output: %w", err)
	}
	return matches, false, nil
}

func parseNullPaths(reader io.Reader, limit int, include func(string) (bool, error)) ([]string, bool, error) {
	buffered := bufio.NewReader(reader)
	paths := make([]string, 0, min(limit+1, 64))
	for {
		value, err := buffered.ReadString(0)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, fmt.Errorf("read ripgrep paths: %w", err)
		}
		if len(value) > 0 {
			value = strings.TrimSuffix(value, "\x00")
			if !utf8.ValidString(value) {
				return nil, false, errors.New("ripgrep returned a non-UTF-8 path")
			}
			value = cleanRipgrepPath(value)
			if include != nil {
				matched, matchErr := include(value)
				if matchErr != nil {
					return nil, false, matchErr
				}
				if matched {
					paths = append(paths, value)
				}
			} else {
				paths = append(paths, value)
			}
			if len(paths) > limit {
				return paths[:limit], true, nil
			}
		}
		if errors.Is(err, io.EOF) {
			return paths, false, nil
		}
	}
}

func globPathFilter(pattern string) func(string) (bool, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil
	}
	return func(path string) (bool, error) {
		return workspace.GlobMatches(pattern, path)
	}
}

func decodeRipgrepText(value ripgrepText) (string, error) {
	if value.Text != "" || value.Bytes == "" {
		return value.Text, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(value.Bytes)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

func cleanRipgrepPath(path string) string {
	path = filepath.ToSlash(filepath.Clean(path))
	return strings.TrimPrefix(path, "./")
}

func trimSearchPreview(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) <= max {
		return value
	}
	return value[:max] + "..."
}

func boundedSearchLimit(requested, maximum int) int {
	if requested <= 0 || requested > maximum {
		return maximum
	}
	return requested
}

func isNoMatchesExit(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

func ripgrepCommandError(err error, stderr string) error {
	message := strings.TrimSpace(stderr)
	if message == "" {
		return fmt.Errorf("ripgrep failed: %w", err)
	}
	return fmt.Errorf("ripgrep failed: %w: %s", err, message)
}
