package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRipgrepSearchArgs(t *testing.T) {
	args := ripgrepSearchArgs(SearchInput{
		Query: "Alpha", Glob: "**/*.go", ExcludeGlobs: []string{"**/*_test.go"},
		CaseSensitive: true, Word: true, IncludeHidden: true, IncludeIgnored: true,
	}, 4096, "pkg")
	joined := strings.Join(args, " ")
	for _, want := range []string{"--json", "--fixed-strings", "--case-sensitive", "--word-regexp", "--hidden", "--no-ignore", "!**/*_test.go", "-- Alpha pkg"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ripgrep args missing %q: %#v", want, args)
		}
	}
	if strings.Contains(joined, "--regexp") {
		t.Fatalf("regex mode must use ripgrep's positional pattern: %#v", args)
	}
	regexArgs := ripgrepSearchArgs(SearchInput{Query: "Alpha.*", Regex: true}, 4096, ".")
	if joined := strings.Join(regexArgs, " "); strings.Contains(joined, "--fixed-strings") || !strings.Contains(joined, "-- Alpha.* .") {
		t.Fatalf("regex query was not passed positionally: %#v", regexArgs)
	}
}

func TestParseRipgrepMatchesAndTruncation(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"begin","data":{"path":{"text":"pkg/a.go"}}}`,
		`{"type":"match","data":{"path":{"text":"pkg/a.go"},"lines":{"text":"Alpha()\n"},"line_number":2,"submatches":[{"match":{"text":"Alpha"},"start":0,"end":5}]}}`,
		`{"type":"match","data":{"path":{"text":"pkg/b.go"},"lines":{"text":"call Alpha()\r\n"},"line_number":7,"submatches":[{"match":{"text":"Alpha"},"start":5,"end":10}]}}`,
		`{"type":"summary","data":{}}`,
	}, "\n")
	matches, truncated, err := parseRipgrepMatches(strings.NewReader(stream), 1, 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(matches) != 1 || matches[0].Path != "pkg/a.go" || matches[0].Line != 2 || matches[0].Column != 1 || matches[0].LineHash == "" {
		t.Fatalf("unexpected parsed matches: %+v truncated=%v", matches, truncated)
	}
}

func TestParseNullPaths(t *testing.T) {
	paths, truncated, err := parseNullPaths(strings.NewReader("./b.go\x00./a.go\x00./c.go\x00"), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || !reflect.DeepEqual(paths, []string{"b.go", "a.go"}) {
		t.Fatalf("paths=%#v truncated=%v", paths, truncated)
	}
}

func TestRipgrepBackendHonorsIgnoreGlobsWordAndHidden(t *testing.T) {
	rg, err := exec.LookPath("rg")
	if err != nil {
		t.Skip("ripgrep not installed")
	}
	registry, root := testRegistry(t)
	registry.RipgrepPath = rg
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		".gitignore":        "ignored.go\n",
		"visible.go":        "package sample\nfunc Alpha() {}\nvar cat = 1\n",
		"ignored.go":        "func AlphaIgnored() {}\n",
		"visible_test.go":   "func AlphaTest() {}\n",
		".hidden.go":        "func AlphaHidden() {}\n",
		"concatenate.go":    "var concatenate = 1\n",
		"nested/another.go": "func AlphaNested() {}\n",
	} {
		abs := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	session := connectRegistry(t, registry)
	searched := call(t, session, "search", map[string]any{
		"query": "Alpha", "glob": "**/*.go", "exclude_globs": []any{"**/*_test.go"}, "case_sensitive": true,
	}).StructuredContent.(map[string]any)
	if searched["backend"] != "ripgrep" {
		t.Fatalf("unexpected backend: %#v", searched)
	}
	matches := searched["matches"].([]any)
	if len(matches) != 2 || matches[0].(map[string]any)["path"] == "ignored.go" || matches[1].(map[string]any)["path"] == ".hidden.go" {
		t.Fatalf("ignore or glob filtering failed: %#v", matches)
	}

	ignored := call(t, session, "search", map[string]any{
		"query": "AlphaIgnored", "glob": "**/*.go", "case_sensitive": true, "include_ignored": true,
	}).StructuredContent.(map[string]any)
	if len(ignored["matches"].([]any)) != 1 {
		t.Fatalf("include_ignored failed: %#v", ignored)
	}
	word := call(t, session, "search", map[string]any{"query": "cat", "glob": "**/*.go", "word": true, "case_sensitive": true}).StructuredContent.(map[string]any)
	if got := word["matches"].([]any); len(got) != 1 || got[0].(map[string]any)["path"] != "visible.go" {
		t.Fatalf("whole-word search failed: %#v", word)
	}
	hidden := call(t, session, "find", map[string]any{"pattern": "**/*.go", "include_hidden": true, "exclude_globs": []any{"**/*_test.go"}}).StructuredContent.(map[string]any)
	foundHidden := false
	for _, value := range hidden["paths"].([]any) {
		foundHidden = foundHidden || value == ".hidden.go"
	}
	if !foundHidden {
		t.Fatalf("include_hidden failed: %#v", hidden)
	}
	empty := call(t, session, "search", map[string]any{"query": "NotPresentAnywhere", "case_sensitive": true}).StructuredContent.(map[string]any)
	if empty["backend"] != "ripgrep" || len(empty["matches"].([]any)) != 0 {
		t.Fatalf("no-match exit should be successful: %#v", empty)
	}
	limited := call(t, session, "search", map[string]any{"query": "Alpha", "case_sensitive": true, "include_hidden": true, "include_ignored": true, "max_results": 1}).StructuredContent.(map[string]any)
	if limited["truncated"] != true || len(limited["matches"].([]any)) != 1 {
		t.Fatalf("global result limit failed: %#v", limited)
	}
	callError(t, session, "search", map[string]any{"query": "(", "regex": true})
}
