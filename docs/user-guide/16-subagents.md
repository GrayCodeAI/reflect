# Subagents and Personas

Subagents are independent child sessions that handle tasks in parallel. Each subagent has its own context window, enabling the main agent to delegate work without consuming its own context.

Subagents are enabled by default.

---

## How Subagents Work

When Reflect needs to delegate work, it spawns a child session using the `Agent` tool. The child runs with:

- Its own context window (isolated from parent)
- A toolset determined by its type and capability mode
- Optional persona instructions

The parent receives the child's summary when it finishes.

---

## Built-in Agent Types

The `Agent` tool accepts a `subagent_type` parameter:

| Type | Description |
|------|-------------|
| `general-purpose` | Full-capability agent for any task |
| `explore` | Research agent — searches and reads, no edits |
| `plan` | Planning agent — investigates and plans, no edits |

---

## Capability Modes

Restrict a subagent's tools:

| Mode | Read | Write | Execute | Description |
|------|------|-------|---------|-------------|
| `read-only` | Yes | No | No | Read and search only |
| `read-write` | Yes | Yes | No | Read/write files, no shell |
| `execute` | Yes | No | Yes | Read + shell commands |
| `all` | Yes | Yes | Yes | Full tool access |

---

## Spawning Subagents

Parameters for the `Agent` tool:

| Parameter | Description |
|-----------|-------------|
| `prompt` | Task description for the subagent |
| `description` | Short label (3-5 words) |
| `subagent_type` | `general-purpose`, `explore`, or `plan` |
| `persona` | Name of an installed persona for this child |
| `background` | Run in background (returns subagent ID) |
| `capability_mode` | Tool restrictions |
| `isolation` | `none` or `worktree` |
| `resume_from` | Continue previous subagent's conversation |
| `cwd` | Working directory |

---

## Worktree Isolation

For tasks that modify files, use `isolation: worktree`:

```
Agent tool with isolation=worktree
```

This creates an isolated git worktree, preventing conflicts with the parent session. The subagent's changes can be merged back when complete.

---

## Personas

The `Agent` tool and each structured `MultiAgent` task accept a `persona` name.
Store its Markdown definition in `$REFLECT_STATE_DIR/agents/reviewer.md`.
The user-state `agents/agents.yaml` registry also accepts the `preset` field.

```markdown
---
name: reviewer
preset: review
read_only: true
tools: [Read, Grep, Glob]
---
Report findings with file paths.
```

Declare the named preset in the invocation's harness profile or a selected bundle.

```json
{
  "presets": {
    "review": {
      "plugins": [
        {"id": "tool.Glob", "enabled": false},
        {"id": "prompt", "plugin": "prompt.text", "config": {"text": "Check error handling."}}
      ]
    }
  }
}
```

A child request such as `{"prompt":"Review the parser","persona":"reviewer"}` uses
the intersection of parent tools, subagent mode, persona tool list and preset
restrictions. `tools.empty` removes all tools. A child preset can add prompt
instructions using `prompt.text` or `prompt.service`. The latter borrows an
active parent service in a private realm for the lifetime of the child.
A preset can also bind `model` and `loop`. For example, select `model.offline` and
`loop.chat` for a diagnostic child. Native model and loop providers that need
setup use the binding already mounted by the invocation. A chat-only parent
keeps delegated sessions chat-only. Each child inherits permission rules and
spending ceilings.
The parent's launch-time preset declarations also govern nested delegations.

---

## Shared task board

A session and its delegated agents share tasks created with `TaskCreate`. Use
`TaskUpdate` to assign an owner, set dependencies or change status. `TaskList`
and the chat command `/tasks` read the same board. Separate root sessions own
separate boards. Task changes are recorded in the root journal, including
changes made by nested agents. A durable journal restores them on resume.
In browser chat, open **Session activity** to inspect task subjects, owners and status.

## Viewing Subagents

In the TUI:

- **Scrollback** — Subagent lifecycle blocks appear in parent history
- **Tasks pane** — Press `Ctrl+B` to view active/completed subagents
- **Fullscreen view** — Press Enter on a subagent block to see its full transcript

Press `q` or `Esc` to return to the parent view.

---

## Depth Limits

A top-level agent can start a child, and that child can start one further level. The spawn controller rejects requests beyond those two levels.

---

## When to Use Subagents

**Good use cases:**
- Research while parent works on other tasks
- Testing in parallel with implementation
- Code review before committing
- Independent tasks requiring no interaction

**Avoid for:**
- Simple tasks the parent can handle
- Tasks requiring back-and-forth interaction
- Context-light operations

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Sessions](17-sessions.md) | Session management |
| [Execution & Permissions](18-execution-and-permissions.md) | Security isolation |

---

© 2026 GrayCode AI. All rights reserved.