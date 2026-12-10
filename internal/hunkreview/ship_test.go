package hunkreview

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestShipDirtyFirstOrdering: the user's pre-existing dirty file must land
// in its own first commit (no trailer), and the agent commit second with
// the Reflect-Session trailer — the agent commit must not contain the
// user's file.
func TestShipDirtyFirstOrdering(t *testing.T) {
	root := newRepo(t)
	userF := filepath.Join(root, "user.txt")
	agentF := filepath.Join(root, "agent.txt")
	writeFile(t, userF, "user v1\n")
	writeFile(t, agentF, "agent v1\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	// User's pre-existing dirty change (before the turn).
	writeFile(t, userF, "user v2 (pre-existing)\n")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	// Agent edits its own file during the turn.
	tr.BeforeMutate(agentF)
	writeFile(t, agentF, "agent v2\n")
	tr.AfterMutate(agentF)

	res, err := Ship(ctx, tr, ShipOptions{
		SessionID:    "sess-123",
		AgentMessage: "feat: agent work",
	})
	if err != nil {
		t.Fatalf("Ship: %v", err)
	}
	if res.UserCommit == "" || res.AgentCommit == "" {
		t.Fatalf("want both commits, got %+v", res)
	}
	if len(res.UserFiles) != 1 || res.UserFiles[0] != "user.txt" {
		t.Fatalf("user files = %v", res.UserFiles)
	}
	if len(res.AgentFiles) != 1 || res.AgentFiles[0] != "agent.txt" {
		t.Fatalf("agent files = %v", res.AgentFiles)
	}

	// Ordering: user commit is HEAD~1, agent commit is HEAD.
	head := gitRun(t, root, "rev-parse", "HEAD")
	parent := gitRun(t, root, "rev-parse", "HEAD~1")
	if head != res.AgentCommit || parent != res.UserCommit {
		t.Fatalf("order wrong: head=%s agent=%s parent=%s user=%s", head, res.AgentCommit, parent, res.UserCommit)
	}
	// Agent commit contains only agent.txt and carries the trailer.
	agentFiles := gitRun(t, root, "show", "--name-only", "--format=", "HEAD")
	if !strings.Contains(agentFiles, "agent.txt") || strings.Contains(agentFiles, "user.txt") {
		t.Fatalf("agent commit files = %q", agentFiles)
	}
	agentMsg := gitRun(t, root, "log", "-1", "--format=%B")
	if !strings.Contains(agentMsg, "Reflect-Session: sess-123") {
		t.Fatalf("agent commit missing trailer: %q", agentMsg)
	}
	if !strings.HasPrefix(strings.TrimSpace(agentMsg), "feat: agent work") {
		t.Fatalf("agent subject = %q", agentMsg)
	}
	// User commit contains only user.txt and NO trailer.
	userFiles := gitRun(t, root, "show", "--name-only", "--format=", "HEAD~1")
	if !strings.Contains(userFiles, "user.txt") || strings.Contains(userFiles, "agent.txt") {
		t.Fatalf("user commit files = %q", userFiles)
	}
	userMsg := gitRun(t, root, "log", "-1", "--format=%B", "HEAD~1")
	if strings.Contains(userMsg, "Reflect-Session:") {
		t.Fatalf("user commit must not carry the agent trailer: %q", userMsg)
	}
	// Working tree clean afterwards; nothing destroyed.
	if dirty := gitRun(t, root, "status", "--porcelain"); dirty != "" {
		t.Fatalf("tree not clean after ship: %q", dirty)
	}
	data, _ := os.ReadFile(userF)
	if string(data) != "user v2 (pre-existing)\n" {
		t.Fatalf("user content damaged: %q", data)
	}
}

func TestShipNothingToShip(t *testing.T) {
	root := newRepo(t)
	writeFile(t, filepath.Join(root, "a.txt"), "a\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := Ship(ctx, tr, ShipOptions{}); err != ErrNothingToShip {
		t.Fatalf("err = %v, want ErrNothingToShip", err)
	}
}

// TestShipAgentOnlyWhenNoUserDirty: with no pre-existing user changes, Ship
// creates exactly one commit (the agent commit with trailer).
func TestShipAgentOnlyWhenNoUserDirty(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "only.txt")
	writeFile(t, f, "v1\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	writeFile(t, f, "v2\n")
	tr.AfterMutate(f)

	res, err := Ship(ctx, tr, ShipOptions{SessionID: "s1", AgentMessage: "fix: thing"})
	if err != nil {
		t.Fatal(err)
	}
	if res.UserCommit != "" || res.AgentCommit == "" {
		t.Fatalf("res = %+v", res)
	}
	log := gitRun(t, root, "log", "--oneline")
	if strings.Count(log, "\n")+1 != 2 { // initial + agent
		t.Fatalf("want exactly 2 commits, log:\n%s", log)
	}
}
