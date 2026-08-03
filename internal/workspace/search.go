package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

func (w *Workspace) Search(query, path, glob string, excludeGlobs []string, regexMode, caseSensitive, word, includeHidden bool, maxResults int) ([]SearchMatch, bool, error) {
	if query == "" {
		return nil, false, errors.New("query is required")
	}
	if maxResults <= 0 || maxResults > w.MaxSearchResults {
		maxResults = w.MaxSearchResults
	}
	base, err := w.Resolve(path, true)
	if err != nil {
		return nil, false, err
	}
	pattern := regexp.QuoteMeta(query)
	if regexMode {
		pattern = query
	}
	if !caseSensitive {
		pattern = "(?i)" + pattern
	}
	if word {
		pattern = `\b(?:` + pattern + `)\b`
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, false, fmt.Errorf("invalid regular expression: %w", err)
	}
	var includeRE *regexp.Regexp
	if strings.TrimSpace(glob) != "" {
		includeRE, err = compileGlob(glob)
		if err != nil {
			return nil, false, err
		}
	}
	excludeREs, err := compileGlobs(excludeGlobs)
	if err != nil {
		return nil, false, err
	}
	matches := make([]SearchMatch, 0, min(maxResults+1, 64))
	err = filepath.WalkDir(base, func(current string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if current != base && shouldSkipDir(d.Name(), includeHidden) {
				return filepath.SkipDir
			}
			return nil
		}
		if !includeHidden && strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel := w.Relative(current)
		if includeRE != nil && !includeRE.MatchString(rel) && !includeRE.MatchString(d.Name()) {
			return nil
		}
		if matchesAnyGlob(excludeREs, rel, d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > w.MaxFileBytes {
			return nil
		}
		data, err := os.ReadFile(current)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return nil
		}
		if scanText(string(data), re, rel, maxResults+1-len(matches), &matches) {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	truncated := len(matches) > maxResults
	if truncated {
		matches = matches[:maxResults]
	}
	return matches, truncated, nil
}

func scanText(content string, re *regexp.Regexp, path string, remaining int, matches *[]SearchMatch) bool {
	if remaining <= 0 {
		return true
	}
	for lineNo, line := range strings.Split(content, "\n") {
		line = strings.TrimSuffix(line, "\r")
		loc := re.FindStringIndex(line)
		if loc == nil {
			continue
		}
		*matches = append(*matches, SearchMatch{
			Path: path, Line: lineNo + 1, Column: loc[0] + 1, LineHash: LineHash(line), Preview: trimPreview(line, 500),
		})
		remaining--
		if remaining == 0 {
			return true
		}
	}
	return false
}

func compileGlobs(patterns []string) ([]*regexp.Regexp, error) {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		if strings.TrimSpace(pattern) == "" {
			continue
		}
		re, err := compileGlob(pattern)
		if err != nil {
			return nil, err
		}
		compiled = append(compiled, re)
	}
	return compiled, nil
}

func matchesAnyGlob(patterns []*regexp.Regexp, path, name string) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(path) || pattern.MatchString(name) {
			return true
		}
	}
	return false
}
