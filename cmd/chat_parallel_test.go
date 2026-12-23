package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// parallelAgents plays the model of every agent. It reads notes.txt, writes
// result.txt and stops. With the task "read forever" it never stops reading.
type parallelAgents struct {
	mu      sync.Mutex
	results []string
}

func (*parallelAgents) ManagesResilience() bool { return true }

func (*parallelAgents) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return nil, errors.New("not scripted")
}

func (p *parallelAgents) StreamChatContinue(_ context.Context, messages []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	var results []string
	forever := false
	for _, msg := range messages {
		forever = forever || strings.Contains(msg.Content, "read forever")
		for _, result := range msg.ToolResults {
			results = append(results, result.Content)
		}
	}
	events := make(chan types.RelayStreamEvent, 2)
	call := func(name string, args map[string]any) {
		events <- types.RelayStreamEvent{Type: "tool_call", ToolCall: &types.ToolCall{ID: fmt.Sprintf("call%d", len(results)), Name: name, Arguments: args}}
		events <- types.RelayStreamEvent{Type: "done", StopReason: "tool_use"}
	}
	switch {
	case forever || len(results) == 0:
		call("Read", map[string]any{"path": "notes.txt"})
	case len(results) == 1:
		call("Write", map[string]any{"path": "result.txt", "content": "made by an agent\n"})
	default:
		p.mu.Lock()
		p.results = append(p.results, results...)
		p.mu.Unlock()
		events <- types.RelayStreamEvent{Type: "content", Content: "finished"}
		events <- types.RelayStreamEvent{Type: "done", StopReason: "end_turn"}
	}
	close(events)
	return &types.StreamResult{Events: events}, nil
}

// untilStreamEnds quits when a command reports that its stream has ended.
type untilStreamEnds struct{ err error }

func (*untilStreamEnds) Init() tea.Cmd  { return nil }
func (*untilStreamEnds) View() tea.View { return tea.View{} }

func (u *untilStreamEnds) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case streamErrMsg:
		u.err = msg.err
		return u, tea.Quit
	case streamDoneMsg:
		return u, tea.Quit
	}
	return u, nil
}

// parallelTest is a session that may do everything, in a repository where
// notes.txt has an uncommitted change.
type parallelTest struct {
	repo   string
	model  *chatModel
	agents *parallelAgents
}

func newParallelTest(t *testing.T) *parallelTest {
	t.Helper()
	isolateChatCommandSweepEnv(t)
	p := &parallelTest{repo: t.TempDir(), model: newTestChatModel(), agents: &parallelAgents{}}
	notes := filepath.Join(p.repo, "notes.txt")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(notes, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p.git(t, "init", "-q", "-b", "main")
	write("committed\n")
	p.git(t, "add", ".")
	p.git(t, "commit", "-qm", "notes")
	write("the user's unsaved work\n")
	t.Chdir(p.repo)

	registry := tool.NewRegistry(tool.FileReadTool{}, tool.FileWriteTool{})
	p.model.registry = registry
	p.model.session = engine.NewSession("", "test-model", "you are helpful", registry)
	p.model.session.SetTestClient(p.agents)
	p.model.session.WireAgentTool()
	p.model.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	return p
}

func (p *parallelTest) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = p.repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// run returns the error that the command ends with.
func (p *parallelTest) run(t *testing.T, command string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	waiter := &untilStreamEnds{}
	program := tea.NewProgram(waiter, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	p.model.ref.Set(program)
	p.model.handleParallelCommand(strings.Fields(command), "")
	if _, err := program.Run(); err != nil {
		t.Fatal(err)
	}
	return waiter.err
}

// The agents of /parallel may do what the session may do, but must not touch
// the files the user is working on.
func TestParallelAgentsWorkInTheirOwnWorktrees(t *testing.T) {
	p := newParallelTest(t)
	// The second run must not trip over the branches of the first.
	for run := range 2 {
		if err := p.run(t, "/parallel 2 fix the parser | fix the lexer"); err != nil {
			t.Errorf("run %d failed: %v", run+1, err)
		}
	}

	for _, result := range p.agents.results {
		if strings.Contains(result, "unsaved") {
			t.Errorf("an agent works on the user's own files: %q", result)
		}
		if strings.Contains(strings.ToLower(result), "permission") {
			t.Errorf("an agent may not do what the session may do: %q", result)
		}
	}
	if _, err := os.Stat(filepath.Join(p.repo, "result.txt")); err == nil {
		t.Error("an agent wrote result.txt into the user's checkout")
	}
	written := 0
	for line := range strings.Lines(p.git(t, "worktree", "list", "--porcelain")) {
		dir, ok := strings.CutPrefix(strings.TrimSpace(line), "worktree ")
		if !ok || dir == p.repo {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "result.txt")); err == nil {
			written++
		}
	}
	if written != 4 {
		t.Errorf("%d of 4 agents have their result in a worktree of their own", written)
	}
}

func TestParallelReportsAnUnfinishedAgent(t *testing.T) {
	err := newParallelTest(t).run(t, "/parallel 2 read forever | fix the lexer")
	if err == nil {
		t.Fatal("/parallel reports success although an agent never finished its task")
	}
	if !strings.Contains(err.Error(), "read forever") || strings.Contains(err.Error(), "fix the lexer") {
		t.Errorf("error = %v, want only the unfinished task", err)
	}
}
