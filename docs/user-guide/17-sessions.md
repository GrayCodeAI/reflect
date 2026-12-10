# Sessions

Reflect saves every conversation to disk automatically. Whether you work in the TUI, in headless mode, or over ACP, Reflect records the exchange as a session.

---

## What Sessions Are

A session is a persistent conversation with full history:

- All user prompts and agent responses
- Tool calls and results
- TODO/task list state
- Token usage and turn counts
- Subagent sessions

Sessions are identified by a unique session ID and stored under `~/.reflect/sessions/`.

---

## Starting Sessions

### New Session

```
/new
```

This clears the current context and starts fresh.

### Exit

```
/quit
```

Alias: `/exit`

To leave the session but stay in Reflect:

```
/home
```

---

## Resuming Sessions

### From TUI

```
/resume
```

Opens a session picker. Select a session to resume.

### From Command Line

```bash
# Resume specific session
reflect --resume <session-id>

# Continue most recent
reflect --continue

# New session with specific ID
reflect --session-id <uuid> -p "prompt"
```

---

## Forking and Rewinding

### Fork

Branch into a peer agent with copied history:

```
/fork [--worktree] [directive]
```

### Rewind

List conversation checkpoints (user and assistant-text turns) and jump
back to one. Rewinding truncates the conversation context in place; it
does not restore files (use `/snapshot` for file state):

```
/rewind          List checkpoints
/rewind <n>      Rewind to checkpoint n (asks for confirmation)
/rewind last     Undo the last exchange
```

The current session is saved before a confirmed rewind takes effect,
and anything other than `y`/`yes` at the confirmation prompt cancels
it with the conversation unchanged.

---

## Compaction

Compress conversation history to save context:

```
/compact
/compact preserve important context
```

Auto-compact triggers when context window approaches limit.

When compaction drops or summarizes older turns, Reflect retains the verbatim
originals as a transcript segment under the session's `compaction/` directory
(indexed by `INDEX.md`), and the compaction event facts carry a `segment_ids`
pointer to that segment. This is on by default. To restore the legacy event
shape (no `segment_ids` pointers, and no segment capture on the split/truncate
paths), set `REFLECT_COMPACTION_TOMBSTONE=0`.

---

## Session Info

View session details:

```
/status
```

Shows the session ID, model, mode, enabled tools, and cost. `/session` prints a
compact session summary (ID, provider, model, message count).

---

## Headless Sessions

Maintain context across headless calls:

```bash
# Start and capture ID
ID=$(reflect -p "First" --output-format json | jq -r '.sessionId')

# Continue
reflect -p "Second" --resume "$ID"
```

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Execution & Permissions](18-execution-and-permissions.md) | Security isolation |
| [Plan Mode](19-plan-mode.md) | Spec workflow |

---

© 2026 GrayCode AI. All rights reserved.