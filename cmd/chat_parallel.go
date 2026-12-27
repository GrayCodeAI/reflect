package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine"
	parallelfeature "github.com/GrayCodeAI/reflect/internal/features/parallel"
	"github.com/GrayCodeAI/reflect/internal/multiagent/parallel"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// A parallel run owns one transcript entry. Never feed its output or terminal
// state to the foreground stream, which may be handling an unrelated prompt.
type parallelUpdateMsg struct {
	id      uint64
	content string
	done    bool
}

func parallelEntry(id uint64) string { return fmt.Sprintf("parallel/%d", id) }

func (m chatModel) handleParallelUpdate(msg parallelUpdateMsg) (tea.Model, tea.Cmd) {
	if msg.id != m.parallelID || m.quitting || (!msg.done && m.parallelCancel == nil) {
		return m, nil
	}
	if msg.done {
		m.parallelCancel = nil
	}
	tag := parallelEntry(msg.id)
	for i := len(m.messages) - 1; i >= 0; i-- {
		if m.messages[i].role == "system" && m.messages[i].summary == tag {
			m.messages[i].content = msg.content
			m.invalidateViewportCache()
			m.viewDirty = true
			m.updateViewportContent()
			return m, nil
		}
	}
	// Compaction may have removed the launch entry. Keep the final recovery
	// details visible even after an interactive stop cleared parallelCancel.
	if msg.done {
		m.messages = append(m.messages, displayMsg{role: "system", content: msg.content})
		m.viewDirty = true
		m.updateViewportContent()
	}
	return m, nil
}

type parallelWorkerFactory func(dir string) (*engine.Session, error)

// Freeze the parent's policy, tool set and mode at launch. Each child needs a
// separate registry because SetWorkMode and tool promotion change visibility.
func parallelWorkers(parent *engine.Session, registry *tool.Registry) parallelWorkerFactory {
	if registry == nil {
		registry = parent.Tools().Registry()
	}
	if registry == nil {
		registry = tool.NewRegistry()
	}
	var names []string
	for _, t := range registry.PrimaryTools() {
		names = append(names, t.Name())
	}
	registry = registry.Filter(names)
	mode, model := parent.WorkMode(), parent.Model()
	policy := parent.PermSvc().BackgroundPolicy()
	readOnly, sandbox := parent.Tools().ReadOnlyBash(), parent.Tools().SandboxConfig()
	guards := parent.Tools().Guardrails()
	return func(dir string) (*engine.Session, error) {
		const prompt = "You are a coding agent working in an isolated Git worktree. Complete the assigned task there. If permission is required, report what remains blocked."
		child := parent.SubSession(model, prompt, registry.Filter(names))
		if child == nil {
			return nil, errors.New("could not create a parallel session")
		}
		child.SetWorkingDir(dir)
		policy(child.PermSvc(), dir)
		if mode != engine.WorkModeAct {
			if err := child.SetWorkMode(mode); err != nil {
				return nil, err
			}
		}
		child.Tools().SetReadOnlyBash(readOnly || mode != engine.WorkModeAct)
		child.Tools().SetSandboxConfig(sandbox)
		child.Tools().SetGuardrails(guards)
		return child, nil
	}
}

func runParallelTasks(ctx context.Context, root string, req parallelfeature.Request, grid *AgentGrid, create parallelWorkerFactory, update func(string)) string {
	pool := parallel.NewPool(root, "HEAD", req.Workers)
	// Workers can start out of order. Pane numbers follow the submitted tasks.
	panes := make(map[string]*AgentPane, len(req.Tasks))
	for i, desc := range req.Tasks {
		task := pool.AddTask(desc)
		panes[task.ID] = grid.panes[i]
	}

	// Render also resizes each viewport. Serialize it with all pane writes and
	// coalesce token updates to avoid flooding the UI while a chat is running.
	var mu sync.Mutex
	var last time.Time
	report := func(pane *AgentPane, state AgentState, line string, force bool) {
		mu.Lock()
		defer mu.Unlock()
		pane.SetState(state)
		pane.Append(line)
		if force || time.Since(last) >= 150*time.Millisecond {
			update("Parallel tasks · Esc or Ctrl+C to stop\n" + grid.Render())
			last = time.Now()
		}
	}
	err := pool.Run(ctx, func(ctx context.Context, dir string, task *parallel.Task) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		pane := panes[task.ID]
		report(pane, AgentRunning, dir, true)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		child, err := create(dir)
		if err != nil {
			return "", err
		}
		defer child.Close()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		child.AddUser(fmt.Sprintf("Working in isolated worktree: %s\nTask: %s", dir, task.Description))
		events, err := child.Stream(ctx)
		if err != nil {
			return "", err
		}
		out, err := readParallelStream(ctx, events, func(text string) {
			report(pane, AgentRunning, text, false)
		})
		if err != nil {
			report(pane, AgentFailed, err.Error(), true)
		} else {
			report(pane, AgentDone, "Task completed", true)
		}
		return out, err
	})

	// The pool has joined every worker. Report even worktrees that Git
	// created before cancellation or before a worker could start streaming.
	var details strings.Builder
	for _, task := range pool.Results() {
		pane := panes[task.ID]
		if task.Status != parallel.StatusDone {
			pane.SetState(AgentFailed)
		}
		fmt.Fprintf(&details, "\nAgent %s · %s", pane.ID, task.Description)
		if task.Error != nil {
			fmt.Fprintf(&details, " — %v", task.Error)
		}
		if task.WorktreePath != "" {
			fmt.Fprintf(&details, "\n  %s\n  %s", task.Branch, task.WorktreePath)
		}
	}
	title := "Parallel tasks finished"
	if ctx.Err() != nil {
		title = "Parallel tasks stopped"
	} else if err != nil {
		title = "Parallel tasks failed"
	}
	return fmt.Sprintf("%s · %s\n%s\nReview retained worktrees with git worktree list.%s", title, grid.Summary(), grid.Render(), details.String())
}

func readParallelStream(ctx context.Context, events <-chan engine.StreamEvent, progress func(string)) (string, error) {
	var out strings.Builder
	var denied error
	for {
		select {
		case <-ctx.Done():
			return out.String(), ctx.Err()
		case ev, ok := <-events:
			if err := ctx.Err(); err != nil {
				return out.String(), err
			}
			if !ok {
				return out.String(), errors.New("agent stream ended without a completion event")
			}
			switch ev.Type {
			case "content":
				out.WriteString(ev.Content)
				progress(ev.Content)
			case "tool_result":
				// A model can respond with a normal end_turn after being
				// denied a write. Never present that as a completed task.
				if denied == nil && (ev.ToolReason == engine.ToolReasonPermission || ev.ToolReason == engine.ToolReasonApproval) {
					denied = fmt.Errorf("%s was blocked by policy. Review the task in the foreground", ev.ToolName)
				}
			case "error":
				return out.String(), fmt.Errorf("agent failed: %s", ev.Content)
			case "done":
				return out.String(), errors.Join(denied, ev.Incomplete())
			}
		}
	}
}
