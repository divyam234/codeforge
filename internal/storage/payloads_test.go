package storage

import (
	"context"
	"strings"
	"testing"
)

func TestPayloadCaptureOptInAndClear(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.InitActivity(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := s.BeginActivity(ctx, Activity{Session: "test", Tool: "read"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordPayload(ctx, id, "args", "response"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.Payload(ctx, id); err != nil || found {
		t.Fatalf("capture must default off: %v %v", found, err)
	}
	if err = s.SetPayloadCapture(ctx, true); err != nil {
		t.Fatal(err)
	}
	p := PayloadPreview([]byte(`{"path":"README.md","password":"hidden-secret","nested":{"environment":{"key":"hidden-secret"}},"input":"hidden-secret"}`))
	if strings.Contains(p, "hidden-secret") || !strings.Contains(p, "README.md") {
		t.Fatalf("redaction failed: %s", p)
	}
	if err = s.RecordPayload(ctx, id, p, ""); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordPayload(ctx, id, "", "result"); err != nil {
		t.Fatal(err)
	}
	actual, found, err := s.Payload(ctx, id)
	if err != nil || !found || actual.Arguments != p || actual.Response != "result" {
		t.Fatalf("payload: %+v %v %v", actual, found, err)
	}
	if err = s.ClearPayloads(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordPayload(ctx, id, "", "late result"); err != nil {
		t.Fatal(err)
	}
	if _, found, err = s.Payload(ctx, id); err != nil || found {
		t.Fatalf("clear failed: %v %v", found, err)
	}
}
