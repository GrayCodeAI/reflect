package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/session"
)

func TestSessionListAndSessionControlTools(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())

	_ = session.Save(&session.Session{
		ID:       "root-1",
		Name:     "Auth refactor",
		CWD:      "/workspace/app",
		Messages: []session.Message{{Role: "user", Content: "Fix login"}},
	})
	_ = session.Save(&session.Session{
		ID:              "sub-1",
		ParentSessionID: "root-1",
		CWD:             "/workspace/app",
		Messages:        []session.Message{{Role: "user", Content: "Subagent"}},
	})

	// SessionList excludes subagents by default and honors pagination.
	rawList, _ := json.Marshal(map[string]any{"limit": 10})
	out, err := (SessionListTool{}).Execute(context.Background(), rawList)
	if err != nil {
		t.Fatalf("SessionList failed: %v", err)
	}
	if !strings.Contains(out, "root-1") || strings.Contains(out, "sub-1") {
		t.Fatalf("unexpected SessionList result: %q", out)
	}

	// SessionControl validates non-empty message and delegates to SessionSendFn.
	var deliveredTarget, deliveredMsg string
	ctx := WithToolContext(context.Background(), &ToolContext{
		SessionSendFn: func(_ context.Context, targetID, msg string) error {
			if targetID == "self" {
				return fmt.Errorf("SESSION_MESSAGE_SELF: cannot send to self")
			}
			deliveredTarget = targetID
			deliveredMsg = msg
			return nil
		},
	})
	sendRaw, _ := json.Marshal(map[string]any{"session_id": "root-1", "message": "Please wrap up."})
	out, err = (SessionControlTool{}).Execute(ctx, sendRaw)
	if err != nil || deliveredTarget != "root-1" || deliveredMsg != "Please wrap up." || !strings.Contains(out, "delivered") {
		t.Fatalf("SessionControl failed: err=%v target=%q msg=%q out=%q", err, deliveredTarget, deliveredMsg, out)
	}
}
