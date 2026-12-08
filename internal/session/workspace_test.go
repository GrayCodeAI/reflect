package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

func TestWorkspaceAuthorityFormatsAndLegacy(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	saved := &Session{ID: "ssh-bound", RemoteWorkspace: &WorkspaceIdentity{Host: "remote", Root: "attested-root"}, Messages: []Message{{Role: "user", Content: "request"}}}
	if err := SaveWithZstd(saved); err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"jsonl", "sqlite", "generations"} {
		t.Setenv("REFLECT_SESSION_BACKEND", backend)
		got, err := Load(saved.ID)
		if err != nil || got.CheckWorkspace(saved.RemoteWorkspace) != nil || got.CheckWorkspace(nil) == nil {
			t.Fatalf("%s: invalid authority after reload: %v", backend, err)
		}
		child, err := Fork(saved.ID, 0)
		if err != nil || child.CheckWorkspace(saved.RemoteWorkspace) != nil {
			t.Fatalf("%s: lost authority in fork: %v", backend, err)
		}
	}
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	for _, legacy := range []*Session{
		{Messages: []Message{{ToolUse: []ToolCall{{Name: "RemoteRead"}}}}},
		{Events: []eventlog.WireEvent{{Type: eventlog.RequestHeader, Data: json.RawMessage(`{"tools":["RemoteRead"]}`)}}},
		{Events: []eventlog.WireEvent{{Type: eventlog.ToolCall, Data: json.RawMessage(`{"name":"RemoteRun"}`)}}},
	} {
		if legacy.CheckWorkspace(nil) == nil || legacy.CheckWorkspace(saved.RemoteWorkspace) == nil {
			t.Fatal("unbound history with remote capabilities opened")
		}
	}
	if err := os.WriteFile(filepath.Join(sessionsDir(), "broken.jsonl"), []byte("{\"type\":\"session_meta\",\"remote_workspace\":{}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("broken"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("malformed workspace metadata: %v", err)
	}
}
