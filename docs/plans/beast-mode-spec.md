# Reflect "Beast Mode" Spec & Piece-by-Piece Implementation Plan

## Goal

Adopt the highest-leverage architecture and workflow ideas across top open-source agents, commercial coding agents, X.com practitioner loops, engineering articles, and recent arXiv research (2024–2026) directly into Reflect—built in 6 small, independently verified vertical slices.

## Design Pillars & Mapping

| Slice | Pillar | Ecosystem / Research Inspiration | Reflect Integration Point |
|---|---|---|---|
| 1 | Child Worktree Compare, Diff, Merge & Drop | Cursor 2.0 (parallel worktrees), Devin (child sessions) | `internal/gitworktree`, `cmd/chat_subcommand_children.go`, `internal/daemon/routes_sessions.go`, `internal/daemon/web/chat.js` |
| 2 | Fresh-Context "Ralph" Spec Loop | Geoffrey Huntley (Ralph loop), Factory Missions, OpenHands | `internal/engine/spec_loop.go`, `cmd/chat_subcommand_spec.go`, `cmd/spec_cmd.go` |
| 3 | Pre-Flight Ambiguity Guard & CAPA Memory | *Ask or Assume?* (`arXiv:2603.26233`), *CONTRA* (`arXiv:2610.01769`), *ClarifyCodeBench* (`arXiv:2607.00711`), *CAPA* (`arXiv:2607.26611`) | `internal/engine/ambiguity/`, `internal/features/taste/`, `internal/engine/stream.go`, `internal/engine/tool_service.go` |
| 4 | Safe One-Step Git Rollback on `/spec restart` + Auto OS-Sandbox | Plandex (staged rollback), OpenAI Codex CLI (`bwrap`/`seatbelt`), OpenHands | `cmd/chat_subcommand_spec.go`, `internal/contracts/agent/spawn.go`, `internal/engine/agent_session_tool.go`, `internal/sandbox/` |
| 5 | Visual Self-Check on HTML Mockups | v0, Bolt.new, Devin Interactive Browser | `internal/tool/browser.go`, `internal/tool/spec_mockup.go`, `cmd/chat_subcommand_spec.go` |
| 6 | Multi-File `Spec2Repo` & `ClarifyCodeBench` Eval Suite | *Spec2Repo* (`arXiv:2612.13254`), *ClarifyCodeBench* (`arXiv:2607.00711`), SWE-agent | `internal/features/evalloop/`, `cmd/eval_loop.go` |

## Slice Breakdown & Verification Criteria

### Slice 1 — Worktree Compare, Diff, Merge & Drop (`/children compare|diff|merge|drop`)
- `internal/gitworktree/manage.go`: `InspectWorktree(ctx, repoDir, wtPath)`, `DiffWorktree(ctx, repoDir, wtPath, baseBranch)`, `MergeWorktree(ctx, repoDir, branch, strategy)`, `RemoveWorktreeAndBranch(ctx, repoDir, wtPath, branch, force)`.
- Safety: refuse merging into a dirty repo working tree or dropping a worktree with uncommitted/unmerged changes unless `--force` is passed.
- `/children` subcommands in `cmd/chat_subcommand_children.go`: `/children` (list), `/children compare` (status + commits ahead + diff stat across all children), `/children diff <child-id>`, `/children merge <child-id> [ff|squash|merge]`, `/children drop <child-id> [--force]`.
- `GET /v1/sessions/{id}/children` in `internal/daemon/` + documented in `api/openapi.yaml` (keeping `TestOpenAPISpecMatchesRegisteredRoutes` green) + child worktree inspection in `reflect web`.

### Slice 2 — Fresh-Context "Ralph" Spec Loop (`/spec run`)
- `internal/engine/spec_loop.go`: `RunSpecLoop(ctx, SpecLoopConfig)` iterates through unchecked tasks/phases in `.reflect/specs/<slug>/tasks.md`, launching a **fresh** `Session` per slice seeded with `spec.md`, `design.md`, `learnings.md`, and approved `mockups/`.
- Runs deterministic verification command (`VerifyCmd`, or auto-detected via `internal/testrunner`) after each slice; marks completed tasks in `tasks.md` only when verification passes; stops cleanly on max iterations, budget cap, or verification failure.
- Wired via `/spec run` in TUI and `reflect spec run` CLI.

### Slice 3 — Pre-Flight Ambiguity Guard & CAPA Personalized Memory
- `internal/engine/ambiguity/guard.go`: analyzes request + context (underspecified greenfield prompts, conflicting paths, high blast radius) and produces structured `AmbiguityAssessment` (score, missing dimensions, candidate clarifying questions).
- `internal/features/taste/`: `RecordClarification(key, answer, scope)` and `FormatClarificationMemory()` so recurring answers from `AskUserQuestion` / `SpecInterview` suppress duplicate questions (CAPA pattern).
- Wired into `ToolService` / `buildTurnOptions` (`opts.System` advisory/pause when interactive and unresolved high-ambiguity gaps exist, suppressed in unattended `eval`/`subagent` runs).

### Slice 4 — Safe One-Step Git Rollback on `/spec restart` + Child OS-Sandbox
- `/spec restart [--stash]` in `cmd/chat_subcommand_spec.go`: supports safe git stash creation (`git stash push -u -m "reflect-spec-restart-<slug>"`) before restarting, and refuses to drop dirty files unless `--stash` or explicit interactive `y` confirmation is given.
- Add `Sandbox string` (`""|"off"|"auto"|"os"|"docker"`) to `SpawnRequest`, `AgentTool`, and `MultiAgentTool`; when `"auto"`, enables `sandbox.ModeOS` + `PresetWorkspaceWrite` if `BwrapAvailable()` (Linux) or `SeatbeltAvailable()` (macOS) is true, staying explicit if unavailable.

### Slice 5 — Visual Self-Check on HTML Mockups
- `internal/tool/browser.go`: add `inspectURLWithConsoleAndLayout(ctx, url, screenshotPath, wait, width, height)` capturing console errors, uncaught JS exceptions, layout metrics (horizontal overflow, empty body, broken images), and PNG screenshot.
- `SpecMockupTool` (`action: "verify"`): spins up/reuses the loopback `internal/mockup` server, runs the visual+JS check, saves `.verify-<file>.png` inside the mockup dir (hidden dotfile excluded from `ListFiles`), and returns structured diagnostics.
- `/spec mockup verify [file]` in TUI.

### Slice 6 — Multi-File `Spec2Repo` & `ClarifyCodeBench` Eval Suite
- Extend `internal/features/evalloop` with `SpecEvalCase` (`Files`, `TestFiles`, `Clarifications`, `VerifyCmd`) + deterministic scripted clarification oracle + `TKQR`-style early-question metric + `RunSpecEval`.
- Ship built-in multi-file and underspecified clarification cases and expose `reflect eval loop --suite single|spec|clarify|all`.
