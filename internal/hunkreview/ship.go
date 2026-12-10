package hunkreview

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/gitcmd"
)

// ErrNothingToShip is returned by Ship when neither user nor agent files
// have pending changes.
var ErrNothingToShip = errors.New("nothing to ship: working tree is clean")

// ShipOptions controls a Ship invocation.
type ShipOptions struct {
	// SessionID is written as the `Reflect-Session:` trailer on the agent
	// commit. Empty falls back to the tracker's session ID.
	SessionID string
	// UserMessage is the subject for the pre-existing-user-changes commit.
	// Empty uses DefaultUserShipMessage.
	UserMessage string
	// AgentMessage is the subject/body for the agent commit (before the
	// Reflect-Session trailer is appended). Empty uses DefaultAgentShipMessage.
	AgentMessage string
}

// Default ship messages. The user commit carries no Reflect-Session trailer:
// it is the user's own pre-existing work, committed first so it stays
// cleanly separated from agent changes.
const (
	DefaultUserShipMessage  = "chore: commit pre-existing user changes before agent ship"
	DefaultAgentShipMessage = "chore: agent changes"
)

// ShipResult reports the commits Ship created (hashes may be empty when a
// side had nothing to commit).
type ShipResult struct {
	UserCommit  string
	AgentCommit string
	UserFiles   []string
	AgentFiles  []string
}

// Ship commits the user's own dirty changes first (files outside the agent
// patch set, as a separate commit with no trailer), then the agent's files
// as a second commit carrying a `Reflect-Session: <id>` trailer. It never
// touches files outside those two sets. A file the user dirtied before the
// turn AND the agent then edited belongs to the agent set (its baseline
// already contains the user's edit), so no user change is ever destroyed —
// at worst it rides along in the agent commit, which the caller can see in
// AgentFiles.
func Ship(ctx context.Context, tr *Tracker, opts ShipOptions) (ShipResult, error) {
	if tr == nil {
		return ShipResult{}, fmt.Errorf("ship: tracker is nil")
	}
	root := tr.Root()
	if root == "" {
		root = tr.discoverRoot(ctx)
	}
	agentSet := map[string]bool{}
	for _, f := range tr.AgentFiles() {
		agentSet[f] = true
	}
	dirty, err := StatusPaths(ctx, root)
	if err != nil {
		return ShipResult{}, err
	}
	var userFiles []string
	for _, f := range dirty {
		if !agentSet[f] {
			userFiles = append(userFiles, f)
		}
	}
	sort.Strings(userFiles)

	var res ShipResult
	if len(userFiles) > 0 {
		msg := strings.TrimSpace(opts.UserMessage)
		if msg == "" {
			msg = DefaultUserShipMessage
		}
		hash, err := addAndCommit(ctx, root, userFiles, msg)
		if err != nil {
			return res, fmt.Errorf("ship user changes: %w", err)
		}
		res.UserCommit = hash
		res.UserFiles = userFiles
	}

	// Recompute: the user commit moved HEAD; agent files are whatever of the
	// agent set is still dirty.
	dirtyNow, err := StatusPaths(ctx, root)
	if err != nil {
		return res, err
	}
	var agentFiles []string
	for _, f := range dirtyNow {
		if agentSet[f] {
			agentFiles = append(agentFiles, f)
		}
	}
	sort.Strings(agentFiles)
	if len(agentFiles) == 0 && len(userFiles) == 0 {
		return res, ErrNothingToShip
	}
	if len(agentFiles) > 0 {
		msg := strings.TrimSpace(opts.AgentMessage)
		if msg == "" {
			msg = DefaultAgentShipMessage
		}
		sid := strings.TrimSpace(opts.SessionID)
		if sid == "" {
			sid = tr.SessionID()
		}
		msg += "\n\nReflect-Session: " + sid + "\n"
		hash, err := addAndCommit(ctx, root, agentFiles, msg)
		if err != nil {
			return res, fmt.Errorf("ship agent changes: %w", err)
		}
		res.AgentCommit = hash
		res.AgentFiles = agentFiles
	}
	return res, nil
}

func addAndCommit(ctx context.Context, root string, files []string, msg string) (string, error) {
	addArgs := append([]string{"add", "-A", "--"}, files...)
	add := gitcmd.Command(ctx, addArgs...)
	add.Dir = root
	if out, err := add.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git add: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	commit := gitcmd.Command(ctx, "commit", "-m", msg)
	commit.Dir = root
	if out, err := commit.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git commit: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	out, err := gitOutput(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}
