# Memory

Memory lets Reflect recall facts, decisions, and corrections from earlier
sessions. Reflect stores memories locally and searches them automatically, so a
new session can reuse relevant context without you repeating yourself.

---

## Workspace notes

Save a short instruction for future requests in the current local workspace.

```bash
reflect notes set "Use make check before submitting changes"
reflect notes show
reflect notes clear
```

In a chat use `/notes set <text>`, `/notes show` or `/notes clear`.
Setting notes replaces the previous text. Reflect stores up to 4,096 bytes
under your user state for this exact directory. Separate checkouts have
separate notes. The default local agent includes these notes in task
requests sent to your chosen model. Profiles with project memory disabled,
fixed system prompts and SSH workspaces skip this feature. Keep secrets
out of the notes. Clearing removes future context and leaves existing
conversation records intact.

Project instructions shared with your team belong in `AGENTS.md`. Opening
the terminal leaves this file alone by default. Use `/agents-init` to
create one deliberately, or set `REFLECT_AUTO_INIT=1` for the one-time
startup generator. `REFLECT_DISABLE_AUTO_INIT` still disables it.

## What Memory Is

Without memory, each session starts fresh. With memory, Reflect can carry
forward:

- Project conventions you explained before
- Debugging steps that worked
- Architectural decisions
- Corrections you made to the agent's behaviour

Memory is a local subsystem built into Reflect. It stores files under Reflect's
state directory; no external service is required.

---

## How Memory Is Captured

Memory capture is automatic. Reflect looks for signals in the conversation —
explicit requests such as "remember this", corrections such as "don't do X",
and durable statements such as "convention: ..." or "always use ...". It also
writes a short session-goal memory when a session ends.

You do not need to enable memory or run a command to save a fact. To make a
memory explicit, say so in the prompt:

```text
Remember that this repo formats Go with gofumpt, not gofmt.
```

Reflect also consolidates and prunes memories in the background so the set stays
useful.

---

## How Memory Is Stored

Reflect has two local memory stores, both under the per-user state directory
(`storage.StateDir()` — by default `~/.reflect/state`, overridable with
`REFLECT_STATE_DIR`):

| Location | Contents |
|----------|----------|
| `<state dir>/memory/MEMORY.md` + `<state dir>/memory/topics/<slug>.md` | Bounded auto-memory: a small always-loaded index plus topic files loaded on demand |
| `<state dir>/memories/<id>.json` | Extracted JSON memory records |

Memory files are plain text and JSON. You can read them directly and back
them up. For the bounded auto-memory store there is also a destructive
"forget": the Memory tool's `remove` action (and deleting the topic file).
Removing a JSON record's file deletes that record.

---

## How Memory Is Recalled

On each turn, Reflect searches core memories, project notes, evolving
guidelines, and related stores, then injects the most relevant results into the
model context within a token budget. Recall is automatic — you do not invoke it.

When memory is used, the injected block appears as `## Relevant Memories`.

---

## Inspecting Memory

The bounded auto-memory store has two surfaces:

- **`/memory`** (the TUI subcommand): `/memory list` shows the index
  entries — plus any topic files on disk that are not yet in the index,
  marked `(unindexed)` — `/memory show <slug>` prints one topic, and
  `/memory edit [slug]` opens the index or a topic file in `$EDITOR`.
  Bare `/memory` shows the same memory listing and then appends the
  project's `AGENTS.md` instructions (see
  [Project Rules](12-project-rules.md) for that file).
- **The Memory tool** (model-callable, default off — enable with the
  `memory_tool` setting or `REFLECT_MEMORY_TOOL=1`): `add`, `patch`,
  `remove`, `list`, and `get` actions over the same store. Its `list`
  output marks unindexed topic files the same way.

For the JSON records store there is no dedicated browser command; use the
filesystem:

```bash
ls <state dir>/memories/
cat <state dir>/memories/<id>.json
```

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Project Rules](12-project-rules.md) | `AGENTS.md` project instructions |
| [Sessions](17-sessions.md) | Conversation persistence |
| [Headless Mode](14-headless-mode.md) | Non-interactive usage |

---

© 2026 GrayCode AI. All rights reserved.
