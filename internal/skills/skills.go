package skills

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/divyam234/codeforge/internal/mcp"
	"gopkg.in/yaml.v3"
)

const codeforgeSkillURI = "skill://codeforge/codeforge/SKILL.md"

//go:embed codeforge/SKILL.md
var codeforgeSkill []byte

func Register(server *mcp.Server, dir string) error {
	if err := mcp.AddSkill(server, mcp.Skill{
		URI: codeforgeSkillURI,
		Frontmatter: map[string]any{
			"name":        "codeforge",
			"description": "Use CodeForge for workspace-scoped software engineering: inspect repositories, follow AGENTS.md instructions, make safe edits, run commands and tests, manage plans/todos, and validate changes end to end.",
		},
		Files: []mcp.SkillFile{{
			URI:      codeforgeSkillURI,
			MIMEType: "text/markdown",
			Content:  codeforgeSkill,
		}},
	}); err != nil {
		return err
	}
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	return registerDirectory(server, dir)
}

func registerDirectory(server *mcp.Server, root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("read skills directory: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		skill, err := loadSkill(filepath.Join(root, entry.Name()), entry.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("load skill %s: %w", entry.Name(), err)
		}
		if err := mcp.AddSkill(server, skill); err != nil {
			return fmt.Errorf("register skill %s: %w", entry.Name(), err)
		}
	}
	return nil
}

func loadSkill(dir, directoryName string) (mcp.Skill, error) {
	skillPath := filepath.Join(dir, "SKILL.md")
	skillMarkdown, err := os.ReadFile(skillPath)
	if err != nil {
		return mcp.Skill{}, err
	}
	frontmatter, err := parseFrontmatter(skillMarkdown)
	if err != nil {
		return mcp.Skill{}, err
	}
	name, _ := frontmatter["name"].(string)
	if name != directoryName {
		return mcp.Skill{}, fmt.Errorf("frontmatter name %q must match directory %q", name, directoryName)
	}

	var files []mcp.SkillFile
	err = filepath.WalkDir(dir, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink is not allowed: %s", filePath)
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular skill file is not allowed: %s", filePath)
		}
		content, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, filePath)
		if err != nil {
			return err
		}
		uri := (&url.URL{Scheme: "skill", Host: "codeforge", Path: "/" + filepath.ToSlash(filepath.Join(directoryName, rel))}).String()
		files = append(files, mcp.SkillFile{URI: uri, MIMEType: mimeType(filePath), Content: content})
		return nil
	})
	if err != nil {
		return mcp.Skill{}, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].URI < files[j].URI })
	uri := (&url.URL{Scheme: "skill", Host: "codeforge", Path: "/" + directoryName + "/SKILL.md"}).String()
	return mcp.Skill{URI: uri, Frontmatter: frontmatter, Files: files}, nil
}

func parseFrontmatter(markdown []byte) (map[string]any, error) {
	markdown = bytes.TrimPrefix(markdown, []byte("\xef\xbb\xbf"))
	if !bytes.HasPrefix(markdown, []byte("---\n")) {
		return nil, errors.New("SKILL.md must start with YAML frontmatter")
	}
	rest := markdown[len("---\n"):]
	end := bytes.Index(rest, []byte("\n---\n"))
	if end < 0 {
		return nil, errors.New("SKILL.md frontmatter is not terminated")
	}
	var frontmatter map[string]any
	if err := yaml.Unmarshal(rest[:end], &frontmatter); err != nil {
		return nil, fmt.Errorf("parse SKILL.md frontmatter: %w", err)
	}
	if frontmatter == nil {
		return nil, errors.New("SKILL.md frontmatter is empty")
	}
	return frontmatter, nil
}

func mimeType(path string) string {
	if value := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); value != "" {
		return value
	}
	return "application/octet-stream"
}
