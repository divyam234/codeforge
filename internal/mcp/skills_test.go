package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSkillExtensionListGetAndRead(t *testing.T) {
	server := NewServer("test", "1", "instructions", slog.New(slog.NewTextHandler(io.Discard, nil)))
	skillMD := []byte("---\nname: test-skill\ndescription: Test skill\n---\n\n# Test skill\n")
	reference := []byte("supporting reference\n")
	const skillURI = "skill://example/test-skill/SKILL.md"
	const referenceURI = "skill://example/test-skill/references/reference.md"
	if err := AddSkill(server, Skill{
		URI: skillURI,
		Frontmatter: map[string]any{
			"name":        "test-skill",
			"description": "Test skill",
		},
		Files: []SkillFile{
			{URI: skillURI, MIMEType: "text/markdown", Content: skillMD},
			{URI: referenceURI, MIMEType: "text/markdown", Content: reference},
		},
	}); err != nil {
		t.Fatal(err)
	}

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "skills-test", Version: "1"}, nil)
	if err := sdkmcp.AddSendingCustomMethod[*ListSkillsParams, *ListSkillsResult](client, "skills/list"); err != nil {
		t.Fatal(err)
	}
	if err := sdkmcp.AddSendingCustomMethod[*GetSkillParams, *GetSkillResult](client, "skills/get"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	httpServer := httptest.NewServer(server.HTTPHandler())
	defer httpServer.Close()
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	initialize := session.InitializeResult()
	if initialize == nil || initialize.Capabilities == nil {
		t.Fatalf("missing initialize capabilities: %#v", initialize)
	}
	settings, ok := initialize.Capabilities.Extensions[SkillsExtensionID]
	if !ok {
		t.Fatalf("skills extension not advertised: %#v", initialize.Capabilities.Extensions)
	}
	if _, ok := settings.(map[string]any); !ok {
		t.Fatalf("skills extension settings = %#v, want object", settings)
	}

	listed, err := sdkmcp.CallCustomMethod[*ListSkillsParams, *ListSkillsResult](ctx, session, "skills/list", &ListSkillsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if listed.ResultType != "complete" || listed.CacheScope != "public" || listed.TTLMs <= 0 || listed.NextCursor != "" || len(listed.Skills) != 1 {
		t.Fatalf("unexpected skills/list result: %#v", listed)
	}
	entry := listed.Skills[0]
	if entry.URI != skillURI || entry.Frontmatter["name"] != "test-skill" || len(entry.Resources) != 2 {
		t.Fatalf("unexpected skill entry: %#v", entry)
	}
	wantDigests := map[string]string{
		skillURI:     digest(skillMD),
		referenceURI: digest(reference),
	}
	for _, resource := range entry.Resources {
		if resource.Digest != wantDigests[resource.URI] {
			t.Fatalf("digest for %s = %q, want %q", resource.URI, resource.Digest, wantDigests[resource.URI])
		}
	}

	got, err := sdkmcp.CallCustomMethod[*GetSkillParams, *GetSkillResult](ctx, session, "skills/get", &GetSkillParams{URI: skillURI})
	if err != nil {
		t.Fatal(err)
	}
	if got.ResultType != "complete" || got.Skill.URI != skillURI || len(got.Skill.Resources) != 2 {
		t.Fatalf("unexpected skills/get result: %#v", got)
	}

	read, err := session.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: skillURI})
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Contents) != 1 || read.Contents[0].URI != skillURI || read.Contents[0].MIMEType != "text/markdown" || read.Contents[0].Text != string(skillMD) {
		t.Fatalf("unexpected resources/read result: %#v", read)
	}
}

func TestServerWithoutSkillsDoesNotAdvertiseExtension(t *testing.T) {
	server := NewServer("test", "1", "instructions", slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	httpServer := httptest.NewServer(server.HTTPHandler())
	defer httpServer.Close()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "no-skills-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if initialize := session.InitializeResult(); initialize != nil && initialize.Capabilities != nil {
		if _, ok := initialize.Capabilities.Extensions[SkillsExtensionID]; ok {
			t.Fatalf("skills extension advertised without skills: %#v", initialize.Capabilities.Extensions)
		}
	}
}

func TestAddSkillRejectsInvalidManifest(t *testing.T) {
	server := NewServer("test", "1", "instructions", slog.New(slog.NewTextHandler(io.Discard, nil)))
	err := AddSkill(server, Skill{
		URI:         "skill://example/wrong/SKILL.md",
		Frontmatter: map[string]any{"name": "right", "description": "Mismatch"},
		Files:       []SkillFile{{URI: "skill://example/wrong/SKILL.md", Content: []byte("x")}},
	})
	if err == nil || !strings.Contains(err.Error(), "must match frontmatter name") {
		t.Fatalf("unexpected validation error: %v", err)
	}
}

func digest(content []byte) string {
	hash := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(hash[:])
}
