# P0-2: Instruction-loader truth (`ZERO.md` / multi-level `AGENTS.md`)

Status: Implemented (2026-12-10; `go build ./...` and the `internal/config`
test suite pass — see Verification)
Source: Claude memory hierarchy + `paths:` rules (concepts only, no code
copy), Cline conditional rules; report P0-2 / D2 / G18 in
`reports/Top harness features for Reflect.md`, audit §5/§10 in
`research_notes/Top harness features for Reflect/reflect_audit.md`
Existing: single-file first-match-wins loader, 10KB cap
(`internal/config/config.go:19-68` at audit commit `8525e51a`), reading only
`AGENTS.md` (+ legacy `.agents/AGENTS.md`); the repo-root `AGENTS.md` §1 spec
describing `ZERO.md`/`.zero/AGENTS.md`/`~/.reflect/ZERO.md`, 8KiB-per-file
and 32KiB-total caps, and merge-all-levels was not implemented anywhere (D2)
Decision: Adopt-host, option (a) basic merge now (G18 step 1). Full
`paths:`-scoped rules remain P1 and are out of scope here.

## Implemented semantics (repo-root `AGENTS.md` §1)

- Walk from the start directory up to and including the nearest git root
  (a `.git` directory or file), collecting the first matching instruction
  file at each level, ordered general (git root) to specific (start dir).
- Per-level priority: `AGENTS.md` > `ZERO.md` > `.zero/AGENTS.md`, with
  case-insensitive basename matching (exact case preferred, then the
  lexicographically smallest name, for determinism).
- Personal user file `ZERO.md` is lowest precedence and renders first as
  its own `## User guidelines` section, labeled as a personal preference;
  project files render after it as `## Project guidelines (<path>)` so the
  more specific project instructions win on conflict.
- Caps: 8KiB per file (applied to the on-disk content before `@path`
  expansion, preserving the previous expansion behavior) and 32KiB total
  over included (post-expansion) content. Total-cap overflow is shed
  deterministically from the lowest-precedence files first: a file is
  dropped entirely when the remaining excess covers it, otherwise it is
  truncated to fit. Truncations and dropped files are flagged on the
  loaded-file records and called out with `[WARNING: ...]` notes in the
  rendered instructions.
- `@path` context references still expand per file, relative to that
  file's directory and bounded by its git root (`context_refs.go` unchanged).
- Inspector: `config.LoadInstructionFiles[From]` returns
  `[]LoadedInstruction` (path, on-disk bytes, included content,
  truncated/dropped flags, user flag); `FormatInstructionInspector`
  renders the list, and `/context` (bare and `show`) prints it before the
  built context / project-context content. `/memory` now prints the same
  labeled sections. `BuildDeferredContextWithDirs` (the system-prompt
  path) uses the labeled formatter; additional directories contribute only
  their project files so the user file is never duplicated.

## Deviations and compatibility notes

- Backward compatible single-file behavior: `LoadAgentsMD[From]` returns
  the bare file content when exactly one file loads (the historical
  return value), and labeled merged sections when more than one loads.
  Existing config tests pass unchanged. The one intentional behavior
  change for oversized single files is the cap itself: 10KB becomes the
  spec's 8KiB per file.
- The legacy `.agents/AGENTS.md` layout (not in the §1 spec table) is kept
  as a final per-level fallback so existing repositories keep working.
- When no git root exists, the walk continues to the filesystem root,
  matching the previous loader's behavior for non-repo directories; with a
  git root present it stops there, so instructions above the repo (or
  above a nested repo/worktree) never load.
- The user file is searched, first match wins, in `$REFLECT_CONFIG_DIR`,
  then `~/.reflect`, then the OS user-config `reflect` directory
  (`%AppData%\reflect` on Windows). The spec's canonical Linux/macOS path
  is `~/.reflect/ZERO.md`; the extra candidates keep custom config dirs
  and Windows installs working and make tests hermetic.
- Cross-agent files (`CLAUDE.md`, `.cursorrules`, …) still load separately
  in `BuildDeferredContextWithDirs` under the old 10KB cap and are not
  part of the 32KiB instruction total or the inspector. Folding them in
  (and `paths:` scoping, `@import` approval) is future G18 work.

## Verification

- `go build ./...` — pass
- `go test ./internal/config/...` — pass (existing suite unchanged, plus
  the new loader tests below)
- `go test ./cmd/ -run TestContextSubcommand` — pass; full
  `go test ./cmd/` — pass
- Loader-adjacent packages: `internal/features/workspace`,
  `internal/engine/project` — pass
- `go vet ./internal/config/... ./cmd/` and
  `golangci-lint run ./internal/config/... ./cmd/...` — 0 issues
- `gofmt -l` clean on touched files

New tests in `internal/config/instructions_test.go` cover per-level merge
order and priority, git-root and nested-git stop, `.zero` inclusion,
per-file and total caps (drop-lowest-first and partial truncation), user
file lowest precedence and labeling, case-insensitive basenames,
per-level `@path` expansion, single-file legacy compatibility, inspector
output (exact snapshot), and user-file-once rendering for extra dirs.
`cmd/chat_subcommand_context_test.go` covers the `/context` inspector.
