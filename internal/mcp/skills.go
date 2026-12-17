package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"encoding/base64"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/panyam/mcpkit/core"
)

const (
	SkillsExtensionID = "io.modelcontextprotocol/skills"
	skillsPageSize    = 100
	skillsCacheTTLMs  = 60_000
)

type SkillFile struct {
	URI      string
	MIMEType string
	Content  []byte
}

type Skill struct {
	URI         string
	Frontmatter map[string]any
	Files       []SkillFile
}

type SkillResource struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
}

type SkillEntry struct {
	URI         string          `json:"uri"`
	Frontmatter map[string]any  `json:"frontmatter"`
	Resources   []SkillResource `json:"resources"`
}

type ListSkillsParams struct {
	sdkmcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type ListSkillsResult struct {
	sdkmcp.ResultBase
	sdkmcp.Cacheable
	ResultType string       `json:"resultType"`
	NextCursor string       `json:"nextCursor,omitempty"`
	Skills     []SkillEntry `json:"skills"`
}

type GetSkillParams struct {
	sdkmcp.ParamsBase
	URI string `json:"uri"`
}

type GetSkillResult struct {
	sdkmcp.ResultBase
	sdkmcp.Cacheable
	ResultType string     `json:"resultType"`
	Skill      SkillEntry `json:"skill"`
}

type skillRegistry struct {
	methodsRegistered bool
	entries           map[string]SkillEntry
}

func newSkillRegistry() skillRegistry {
	return skillRegistry{entries: make(map[string]SkillEntry)}
}

func AddSkill(s *Server, skill Skill) error {
	entry, files, err := prepareSkill(skill)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.registrationClosed {
		return errors.New("MCP registration is closed")
	}
	if _, exists := s.skills.entries[entry.URI]; exists {
		return fmt.Errorf("duplicate skill URI %q", entry.URI)
	}
	if !s.skills.methodsRegistered {
		if err := registerSkillMethods(s); err != nil {
			return err
		}
		s.sdk.RegisterExtension(skillExtension{})
		s.skills.methodsRegistered = true
	}

	for _, file := range files {
		file := file
		size := int64(len(file.Content))
		resource := core.ResourceDef{URI: file.URI, Name: resourceName(file.URI), MimeType: file.MIMEType, Size: &size}
		s.sdk.RegisterResource(resource, func(_ core.ResourceContext, req core.ResourceRequest) (core.ResourceResult, error) {
			contents := core.ResourceReadContent{URI: file.URI, MimeType: file.MIMEType}
			if isTextResource(file.MIMEType, file.Content) {
				contents.Text = string(file.Content)
			} else {
				contents.Blob = base64.StdEncoding.EncodeToString(file.Content)
			}
			ttl := skillsCacheTTLMs
			return core.ResourceResult{TTLMs: &ttl, CacheScope: "public", Contents: []core.ResourceReadContent{contents}}, nil
		})
	}

	s.skills.entries[entry.URI] = entry
	return nil
}

type skillExtension struct{}

func (skillExtension) Extension() core.Extension {
	return core.Extension{ID: SkillsExtensionID, Settings: map[string]any{}}
}

func registerSkillMethods(s *Server) error {
	s.sdk.HandleMethod("skills/list", func(_ core.MethodContext, id json.RawMessage, raw json.RawMessage) *core.Response {
		var p ListSkillsParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return core.NewErrorResponse(id, -32602, err.Error())
			}
		}
		out, err := s.listSkills(&p)
		if err != nil {
			return core.NewErrorResponse(id, -32602, err.Error())
		}
		return core.NewResponse(id, out)
	})
	s.sdk.HandleMethod("skills/get", func(_ core.MethodContext, id json.RawMessage, raw json.RawMessage) *core.Response {
		var p GetSkillParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return core.NewErrorResponse(id, -32602, err.Error())
			}
		}
		out, err := s.getSkill(&p)
		if err != nil {
			return core.NewErrorResponse(id, -32602, err.Error())
		}
		return core.NewResponse(id, out)
	})
	return nil
}

func (s *Server) listSkills(params *ListSkillsParams) (*ListSkillsResult, error) {
	if params == nil {
		params = &ListSkillsParams{}
	}
	start, err := parseSkillCursor(params.Cursor)
	if err != nil {
		return nil, err
	}

	s.mu.RLock()
	uris := make([]string, 0, len(s.skills.entries))
	for uri := range s.skills.entries {
		uris = append(uris, uri)
	}
	sort.Strings(uris)
	if start > len(uris) {
		s.mu.RUnlock()
		return nil, fmt.Errorf("invalid skills/list cursor %q", params.Cursor)
	}
	end := min(start+skillsPageSize, len(uris))
	entries := make([]SkillEntry, 0, end-start)
	for _, uri := range uris[start:end] {
		entries = append(entries, cloneSkillEntry(s.skills.entries[uri]))
	}
	s.mu.RUnlock()

	result := &ListSkillsResult{
		Cacheable:  sdkmcp.Cacheable{TTLMs: skillsCacheTTLMs, CacheScope: "public"},
		ResultType: "complete",
		Skills:     entries,
	}
	if end < len(uris) {
		result.NextCursor = strconv.Itoa(end)
	}
	return result, nil
}

func (s *Server) getSkill(params *GetSkillParams) (*GetSkillResult, error) {
	if params == nil || strings.TrimSpace(params.URI) == "" {
		return nil, errors.New("skills/get requires uri")
	}
	s.mu.RLock()
	entry, ok := s.skills.entries[params.URI]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("skill not found: %s", params.URI)
	}
	return &GetSkillResult{
		Cacheable:  sdkmcp.Cacheable{TTLMs: skillsCacheTTLMs, CacheScope: "public"},
		ResultType: "complete",
		Skill:      cloneSkillEntry(entry),
	}, nil
}

func prepareSkill(skill Skill) (SkillEntry, []SkillFile, error) {
	uri := strings.TrimSpace(skill.URI)
	parsed, err := parseSkillURI(uri)
	if err != nil {
		return SkillEntry{}, nil, err
	}
	frontmatter, err := cloneFrontmatter(skill.Frontmatter)
	if err != nil {
		return SkillEntry{}, nil, err
	}
	name, _ := frontmatter["name"].(string)
	if strings.TrimSpace(name) == "" {
		return SkillEntry{}, nil, errors.New("skill frontmatter requires non-empty name")
	}
	if description, _ := frontmatter["description"].(string); strings.TrimSpace(description) == "" {
		return SkillEntry{}, nil, errors.New("skill frontmatter requires non-empty description")
	}
	if path.Base(path.Dir(parsed.Path)) != name {
		return SkillEntry{}, nil, fmt.Errorf("skill URI directory %q must match frontmatter name %q", path.Base(path.Dir(parsed.Path)), name)
	}
	if len(skill.Files) == 0 {
		return SkillEntry{}, nil, errors.New("skill requires at least SKILL.md")
	}

	files := make([]SkillFile, 0, len(skill.Files))
	resources := make([]SkillResource, 0, len(skill.Files))
	seen := make(map[string]struct{}, len(skill.Files))
	hasSkillMD := false
	for _, input := range skill.Files {
		file, err := prepareSkillFile(parsed, input)
		if err != nil {
			return SkillEntry{}, nil, err
		}
		if _, exists := seen[file.URI]; exists {
			return SkillEntry{}, nil, fmt.Errorf("duplicate skill resource URI %q", file.URI)
		}
		seen[file.URI] = struct{}{}
		if file.URI == uri {
			hasSkillMD = true
		}
		hash := sha256.Sum256(file.Content)
		resources = append(resources, SkillResource{URI: file.URI, Digest: "sha256:" + hex.EncodeToString(hash[:])})
		files = append(files, file)
	}
	if !hasSkillMD {
		return SkillEntry{}, nil, fmt.Errorf("skill files must include %q", uri)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].URI < files[j].URI })
	sort.Slice(resources, func(i, j int) bool { return resources[i].URI < resources[j].URI })
	return SkillEntry{URI: uri, Frontmatter: frontmatter, Resources: resources}, files, nil
}

func parseSkillURI(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("skill URI is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return nil, fmt.Errorf("skill URI must be absolute: %q", raw)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("skill URI must not contain query or fragment: %q", raw)
	}
	if path.Base(parsed.Path) != "SKILL.md" {
		return nil, fmt.Errorf("skill URI must end in SKILL.md: %q", raw)
	}
	return parsed, nil
}

func prepareSkillFile(skillURI *url.URL, input SkillFile) (SkillFile, error) {
	raw := strings.TrimSpace(input.URI)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return SkillFile{}, fmt.Errorf("skill resource URI must be absolute: %q", raw)
	}
	if parsed.Scheme != skillURI.Scheme || parsed.Host != skillURI.Host || parsed.RawQuery != "" || parsed.Fragment != "" {
		return SkillFile{}, fmt.Errorf("skill resource %q must share the skill origin", raw)
	}
	skillDir := path.Clean(path.Dir(skillURI.Path))
	resourcePath := path.Clean(parsed.Path)
	if resourcePath != skillURI.Path && !strings.HasPrefix(resourcePath, strings.TrimSuffix(skillDir, "/")+"/") {
		return SkillFile{}, fmt.Errorf("skill resource %q escapes skill directory", raw)
	}
	mimeType := strings.TrimSpace(input.MIMEType)
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return SkillFile{URI: raw, MIMEType: mimeType, Content: bytes.Clone(input.Content)}, nil
}

func cloneFrontmatter(frontmatter map[string]any) (map[string]any, error) {
	if frontmatter == nil {
		return nil, errors.New("skill frontmatter is required")
	}
	data, err := json.Marshal(frontmatter)
	if err != nil {
		return nil, fmt.Errorf("marshal skill frontmatter: %w", err)
	}
	var cloned map[string]any
	if err := json.Unmarshal(data, &cloned); err != nil {
		return nil, fmt.Errorf("clone skill frontmatter: %w", err)
	}
	return cloned, nil
}

func cloneSkillEntry(entry SkillEntry) SkillEntry {
	frontmatter, _ := cloneFrontmatter(entry.Frontmatter)
	resources := append([]SkillResource(nil), entry.Resources...)
	return SkillEntry{URI: entry.URI, Frontmatter: frontmatter, Resources: resources}
}

func parseSkillCursor(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(cursor)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("invalid skills/list cursor %q", cursor)
	}
	return value, nil
}

func resourceName(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	name := path.Base(parsed.Path)
	if name == "." || name == "/" || name == "" {
		return raw
	}
	return name
}

func isTextResource(mimeType string, content []byte) bool {
	mimeType = strings.ToLower(strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0]))
	return strings.HasPrefix(mimeType, "text/") || mimeType == "application/json" || mimeType == "application/yaml" || mimeType == "application/x-yaml" || utf8.Valid(content)
}
