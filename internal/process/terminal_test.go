package process

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestInteractivePTY(t *testing.T) {
	m := NewManager(t.TempDir(), "unrestricted", nil, "/bin/sh", 2, 65536, 5*time.Second, "inherit", nil)
	p, err := m.Start(StartRequest{Command: "test -t 0 && test -t 1 && printf 'READY\\n'; read line; stty size; printf 'INPUT=%s\\n' \"$line\"", PTY: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Cancel(p.SessionID)
	w, err := m.Wait(context.Background(), p.SessionID, "pattern", "READY", 0, time.Second)
	if err != nil || !w.Satisfied {
		t.Fatalf("not ready: %+v %v", w, err)
	}
	if err := m.Resize(p.SessionID, 35, 90); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteStdin(p.SessionID, "hello\n", false); err != nil {
		t.Fatal(err)
	}
	w, err = m.Wait(context.Background(), p.SessionID, "exit", "", 0, 3*time.Second)
	if err != nil || !w.Satisfied || w.Poll.Status != "succeeded" || !strings.Contains(w.Poll.Output, "35 90") || !strings.Contains(w.Poll.Output, "INPUT=hello") {
		t.Fatalf("PTY exit: %+v %v", w, err)
	}
}
