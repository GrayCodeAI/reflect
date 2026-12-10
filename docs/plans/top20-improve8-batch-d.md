# Top20 improve8 — batch D

Base: `main` @ `ce300c72`. Implements audit9 candidates 7, 8, 9 (with the
conservative retention constant below), 10 (scoped subset), and 11, exactly as
briefed. No push/PR/merge in this batch.

## Item 1 — Missed UTF-8 truncations + dedupe

Named sites (audit9 candidate 7):

- `truncateForReview` (`internal/engine/self_review.go:178`) byte-slices head
  and tail; it feeds the model-visible self-review prompt
  (`buildSelfReviewPrompt`, live via `ReviewBeforeWrite`).
- `truncateSummary` (`internal/engine/agent_session_tool.go:385`) is a bare
  `s[:n]`; callers feed `SpawnResult.Summary` (parent-model-visible Agent tool
  output) and the journal subagent `Label`.
- `truncateForPrompt` (`internal/engine/review/critic.go:167`) is identical
  logic to `truncateForReview` (audit9 candidate 7 dedupe half).

Consolidation decision: one shared head+tail implementation in
`internal/toolsafety` — `TruncateHeadTail(s, maxLen)` (marker
`"\n... (truncated) ...\n"`, snapped with `TruncateToUTF8Boundary` /
`TruncateTailToUTF8Boundary`). Both existing names stay as thin wrappers
because callers/tests reference them (`truncateForReview` is exercised by
`self_review_test.go`; `truncateForPrompt` by `Critic.BuildPrompt` in the
review package). `truncateSummary` has no test references, so its two callers
migrate to `toolsafety.TruncateToUTF8Boundary` directly and the helper is
deleted.

Same-class sweep: every `[:…]` / `[…:]` site under `internal/engine` was
grep-classified. Fixed-count byte cuts on strings (head or tail) are snapped
with the toolsafety helpers; ASCII output is byte-identical, worst case ≤3
bytes shorter per cut. Classification of the remainder (verified by reading
each site):

- Separator-index cuts — safe, unchanged: cuts at `strings.Index` /
  `LastIndex` / `IndexAny` / `IndexByte` results and fixed-prefix strips
  (`len("GOAL:")` etc.), e.g. `compact/prompt.go`, `adaptive_prompt.go`,
  `ctxmgr/context_collapse.go:102` (first-line branch).
- Rune-slice cuts — safe, unchanged: `[]rune(s)[:n]` conversions
  (`compact.go:275`, `compact/transcript_segments.go:190 truncateRunesStr`,
  `title.go:132`, `tool_activity.go:28`, `safety/permission.go:510`,
  `self_heal.go` rune sites).
- Slice-of-slice cuts — safe, unchanged: message/record/token slices
  (`compact.go`, `compact_split.go`, `classifier_audit.go:196`,
  `control/loop_detect.go:45`, `history/head_tail.go:119`).
- ASCII-only cuts — safe, unchanged: hex digests (`[:8]`, `[:16]`),
  `Sprintf("%d")` digit grouping (`s[:remainder]` in the `formatTokens` /
  `formatNumber` family), commit-hash prefixes.
- Capitalize first-byte pairs (`s[:1]` + `s[1:]`) — unchanged per the
  improve7-C classification (the pair reconstructs the original string; the
  `diff_summarizer.go:466` site is additionally ASCII-gated).
- Streaming-buffer cuts (`streaming/stream_optimizer.go` `DetectStutter` /
  `DetectIncomplete`) — unchanged: `DetectIncomplete` cuts at ASCII break
  points, and per improve7-C streaming writers are out of the snap class
  (consumers re-truncate downstream).
- `conversation_adapter.go` `truncateContent` — resolved by deletion in
  Item 4 below.

Fixed same-class sites beyond the named three (all in `internal/engine`):
`branching/branching.go` (×3), `compact/transcript_segments.go` (×2),
`ctxmgr/context_collapse.go`, `ctxmgr/context_providers.go` (tail),
`ctxmgr/context_packer.go`, `diff/diff_summarizer.go`, `efficient_prompt.go`,
`history/cmd_history.go`, `history/conversation_summarizer.go` (×2),
`integration.go` (`truncateString`), `intelligence/command_suggest.go`,
`io/clipboard.go`, `memory/knowledge.go`, `planning/execution_planner.go`,
`planning/suggested_tasks.go` (×2), `review/consensus.go` (×2),
`safety/permission.go`, `safety/permission_engine.go`,
`scaffold/patterns.go`, `scaffold/fewshot.go` (×2), `search/issue_search.go`,
`search/research_agent.go` (×2), `search/url_scraper.go` (×2), `title.go` (×2),
`validation/test_loop.go`, `workflow/workflow.go`,
`workflow/workspace_diff_report.go` (tail), `errs/error_context.go`.

## Item 2 — `automemory.TopicSlugs` wiring

`Store.TopicSlugs` (`internal/automemory/store.go:322`) had zero callers.
New store method `UnindexedTopicSlugs()` returns on-disk topic slugs minus
index slugs (sorted; `(unindexed)` rendering is the listers' job). Both list
surfaces consume it, listing only — no auto-indexing:

- `/memory` list (`cmd/chat_subcommand_memory.go`, `memoryListText`),
  including the empty-index case.
- Memory tool `list` (`internal/tool/memory_tool.go`), including the
  empty-index case.

Orphans render as `- <slug> (unindexed)` under an "Unindexed topic files"
note saying `show`/`get` can read them and how to adopt them into the index.
A `TopicSlugs` read error is surfaced as a one-line note and never fails the
whole list; a missing topics dir yields no orphans (existing `TopicSlugs`
contract).

## Item 3 — Cross-session hunk-shadow prune (audit9 candidate 9)

Retention rule (the maintainer sign-off this batch was asked to supply
conservatively): **`DefaultShadowRetention = 7 * 24 * time.Hour`** in
`internal/hunkreview`, next to the existing size guards. It is a named code
constant, intentionally tuneable by editing that one value; there is no
settings/env surface in this batch.

Where: `NewTracker` (tracker creation) prunes stale siblings before
returning. `NewTrackerWithShadow` never prunes (explicit/test roots must not
touch the real state dir). Prune errors are ignored — tracker creation never
fails because of housekeeping.

A sibling dir under `<StateDir>/shadow/` is removed only when **every**
conservative check passes; any doubt keeps it:

1. Name is canonical ephemeral: `session-<unixnano>` decimal with no leading
   zeros (`strconv.Itoa(n) == suffix`), mirroring the daemon's ephemeral
   shape but stricter. Named/reattachable session dirs (real session IDs,
   which `/hunks` reattaches to by ID) are never pruned.
2. It is not the current tracker's own session dir.
3. It is a real directory (Lstat), not a symlink; the `shadow/` parent is
   likewise a real non-symlink dir (checked once per prune).
4. Age: the session dir mtime, every turn dir mtime, and every manifest's
   `CreatedAt` are all before `now − retention`. The cheap session-dir mtime
   gate runs first so fresh siblings cost no manifest reads (this matters
   because the daemon mints a tracker per request).
5. Ownership, mirroring `Close`/`ownedTurnDir`: every entry is a
   non-symlink canonical `turn-<n>` dir whose `manifest.json` parses, has
   `session_id` equal to the dir name, and `turn` equal to the dir number.
   A missing, unparsable, mismatched, or zero-`CreatedAt` manifest keeps the
   whole dir — stricter than `Close` (which accepts a manifest-less current
   turn only because it knows its own in-process turn counter). An empty
   session dir has no manifest evidence and is kept (negligible leak).
6. Removal is `RemoveAll` of that one verified session dir only.

## Item 4 — Dead-export hygiene bundle

Each item grep-verified at `ce300c72` before deletion; anything with a
production caller is kept. Evidence (repo-wide `grep -rn` over `*.go`):

- `extensionconsent.DefaultEnsure` / `DefaultApprove`
  (`internal/extensionconsent/consent.go:346-354`): definition only — zero
  prod and zero test callers. **Deleted.**
- `mention.FuzzyMatch` cluster: `FuzzyMatch`, `IsMention`, `ExtractPartial`
  plus helpers `fuzzyScore`, `scoredMatch`, `isIgnoredDir`
  (`internal/mention/mention.go:66,120,125,144-213`): callers are only
  `internal/mention/mention_test.go` (`TestIsMention`, `TestExtractPartial`,
  `TestFuzzyMatch`, `TestFuzzyScore`). Production uses
  `mention.ParseTypedMentions` / `RemoveMentions` (`cmd/mentions.go:33,66`)
  and cmd's own subsequence `FuzzyMatch` (`cmd/autocomplete.go:207`) — a
  different function in a different package. **Cluster + its four tests
  deleted.** `ParseMentions`/`ParseResult`/`resolvePath` are outside the
  briefed cluster and stay (still test-covered).
- `workspace.SortedCandidateAttempts` (`internal/workspace/fanout.go:482`):
  definition only, zero callers anywhere. **Deleted** (with the now-unused
  `sort` import; that function's `sort.Ints` was the file's only `sort.` use).
- `tool.AuditEntry.BackupRef` (`internal/tool/audit.go:22`): definition
  only — no writer, no reader, no test reference. **Field deleted.**
  (`LinesChanged` is kept: it is rendered by `FormatAuditSummary`; the
  populate-vs-delete decision is out of this brief's scope. Old audit JSONL
  lines carrying `backup_ref` still unmarshal — unknown fields are ignored.)
- `engine.ConversationManager` family
  (`internal/engine/conversation_adapter.go` + `_test.go`): repo-wide grep
  finds references only inside those two files — zero production callers,
  superseded by the journal/persistence stack. **Both files deleted.**
  Breadth check: the family's only out-of-file dependency is
  `estimateTokens` in `internal/engine/selective_rag.go:22`, whose only
  production callers were the adapter's four call sites (the `.golangci.yml`
  `unused` linter would flag it once the adapter goes). The same file's
  exported `RetrievalDecision` type has zero references repo-wide (prod and
  tests). `selective_rag.go` is therefore deleted whole as part of the
  family. This also disposes of the family's byte-cut `truncateContent`
  (Item 1 classification).

Explicitly not touched (outside this brief's list, kept per instructions to
keep anything with callers/tests seams): `config.LoadAgentDir`,
`config.FormatInstructionInspector`, `verifyloop.RunLoop`,
`Critic.BuildPrompt` (kept; only its truncate helper is deduped in Item 1).

## Item 5 — User-guide fiction fixes (docs only)

Each claim verified against code at `ce300c72` before editing:

- **External Auth Provider** (`docs/user-guide/02-authentication.md:113-175`):
  `auth_provider_command` / `AuthProviderCommand` /
  `REFLECT_AUTH_PROVIDER_*` / `REFLECT_AUTH_EXPIRED` have **0 hits in all Go
  code**, and `Settings` (`internal/config/settings.go`) has no such fields.
  **Section removed.**
- **`REFLECT_DEPLOYMENT_ROUTING`** is not an env var: zero Go hits as an env
  name (the one hit is a test setting it to `""`). The setting is the
  `deployment_routing` JSON field (`settings.go:100`) consumed via
  `DeploymentRoutingEnabled` (`internal/config/deployment.go:4`). Removed
  the "Or export:" snippet in `02-authentication.md` and the export block in
  `11-custom-models.md:133`; `05-configuration.md:111` already states the
  truth and is unchanged. (The same false export also appears in `README.md`
  and `docs/ECOSYSTEM-CONFIG.md`; those are outside the user-guide scope of
  this brief and are left noted here, not edited.)
- **`REFLECT_LOG_FILE`** (`14-headless-mode.md:153`): 0 Go hits. Daemon
  logging goes to a fixed `DaemonRunDir()/daemon.log`
  (`internal/storage/paths.go:131`, `cmd/daemon.go:214`). **Line removed.**
- **`13-memory.md`**: rewrote the storage/inspection claims to code truth —
  two stores exist: the bounded automemory store at
  `<StateDir>/memory/MEMORY.md` + `topics/<slug>.md`
  (`internal/automemory/store.go:29-53`), surfaced by `/memory`
  list/show/edit (`cmd/chat_subcommand_memory.go`) and the Memory tool
  (`add`/`patch`/`remove`/`list`/`get`, `internal/tool/memory_tool.go` —
  so a destructive remove does exist for this store); and the JSON memory
  store at `<StateDir>/memories/*.json`
  (`internal/intelligence/memory/memory.go:24`, i.e. under the state dir,
  not `~/.reflect/memories/` as previously printed). Bare `/memory` also
  appends AGENTS.md instructions (`chat_subcommand_memory.go:58-60`), which
  the old text half-remembered.

## Tests

- Item 1: rune-validity tests at the snapped sites — `TruncateHeadTail`
  astral/CJK fixtures straddling head and tail cuts (`toolsafety`), plus
  `truncateForReview`/`truncateSummary`-caller coverage in engine
  (`self_review_test.go` extended; agent summary path via existing session
  tests + a direct `truncateSummary`-replacement assertion is covered by the
  toolsafety boundary tests and ASCII-identity of existing suites).
- Item 2: store-level orphan diff test; `/memory` list contains the orphan
  marked unindexed; Memory tool `list` contains it (both surfaces, including
  empty-index cases where practical).
- Item 3: prune keeps fresh, foreign (manifest mismatch / foreign entry /
  symlinked), and current-session dirs, and removes stale verified-owned
  `session-<nano>` dirs (seeded old mtimes + old manifest `CreatedAt`s).
- Item 4: deletions proven by `go build ./...` + affected suites green.
- Item 5: docs only.

Verification commands: `gofmt`/`goimports` on touched files, `go build ./...`,
targeted `go test` per item, then broader affected packages; markdownlint
with the repo's `.markdownlint-cli2.jsonc` if the CI tool is available
locally (`.github/ci-tools/` is not vendored in the worktree; `npx` fallback
only if it resolves offline).
