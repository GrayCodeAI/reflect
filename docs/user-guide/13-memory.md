# Memory

Memory lets Reflect recall facts, decisions, and corrections from earlier
sessions. Reflect stores memories locally and searches them automatically, so a
new session can reuse relevant context without you repeating yourself.

---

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

| Location | Scope | Contents |
|----------|-------|----------|
| `~/.reflect/memories/` | Global | JSON memory records |
| Reflect project state (`memory/` under the project's state directory) | Project | Topic-based Markdown notes |

Memory files are plain text and JSON. You can read them directly, back them up,
or delete a file to forget that item. There is no destructive "forget"
command; removing the file is the supported way to delete a memory.

---

## How Memory Is Recalled

On each turn, Reflect searches core memories, project notes, evolving
guidelines, and related stores, then injects the most relevant results into the
model context within a token budget. Recall is automatic — you do not invoke it.

When memory is used, the injected block appears as `## Relevant Memories`.

---

## Inspecting Memory

There is no dedicated memory browser command. Use the filesystem:

```bash
ls ~/.reflect/memories/
cat ~/.reflect/memories/<id>.json
```

`/memory` is unrelated to this store: it prints the project's `AGENTS.md`
instructions. See [Project Rules](12-project-rules.md) for that file.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Project Rules](12-project-rules.md) | `AGENTS.md` project instructions |
| [Sessions](17-sessions.md) | Conversation persistence |
| [Headless Mode](14-headless-mode.md) | Non-interactive usage |

---

© 2026 GrayCode AI. All rights reserved.
