# Top20 improve9 — batch C

Base: `main` @ `7ead65f0`. Implements audit10 candidates 4 (MCP settings doc
truth) and 5 (remaining unsnapped byte cuts), as briefed. No push/PR/merge in
this batch.

## Item 1 — MCP settings docs truth (docs only)

Every claim below was verified against code at `7ead65f0` before editing:

- **Schema is an array.** `Settings.MCPServers` is `[]MCPServerConfig`
  (`internal/config/settings.go:59`); `Settings.UnmarshalJSON` (`:300-314`)
  plain-delegates, so the object-map example in guide 05 fails to unmarshal
  and the loader warns "failed to parse settings" with no servers from that
  file (`:454-456`). Guide 05's example becomes the array form, each entry
  carrying its `name`.
- **`env` exists and is wired.** `MCPServerConfig.Env` (`settings.go:350-352`:
  explicit environment for a stdio server; the child receives only
  allowlisted parent vars plus these entries) is expanded at startup via
  `expandedMCPEnv(cfg.Env)` (`cmd/chat_tools.go:111`, `:170-182`), with
  `{env:VAR}` interpolation permitted only for trusted settings
  (`settings.go:335-338`, `internal/env/extension.go:192-195`). The parent
  environment is allowlist-filtered (`internal/env/extension.go:9-14,71-102`),
  so guide 07's old advice to export credentials before launching does not
  reach a stdio server — the `env` field (optionally with `{env:VAR}` refs)
  is the mechanism. The other unlisted fields also exist:
  `include_tools`, `exclude_tools`, `timeout_seconds`, `approval_category`
  (`settings.go:353-364`, camelCase aliases at `:367-399`). Guide 07's field
  table gains these rows; the false "no `enabled` or `env` field" sentence is
  replaced. (No `enabled` field exists in the struct — that half of the old
  sentence was true and stays true by omission.)
- **Project settings cannot register MCP servers.** `projectSafeSettings`
  strips `MCPServers` unconditionally (`settings.go:492`), applied on every
  project overlay (`:468-474`); folder trust never restores settings-file
  servers. Guide 07's "Project-Scoped Servers" section is rewritten to say
  so and to point project users at plugins instead — plugin-supplied MCP is
  the separate consent-gated mechanism (`internal/plugin/installed_components.go:42-68`,
  env overrides fail closed there). Guide 05's global-only statement was
  already correct.
- **`REFLECT_DEPLOYMENT_ROUTING` is not an env var.** Zero production Go hits
  (the only hit is a test clearing it, `deployments_ui_test.go:6`). The
  setting is `deployment_routing` in settings (`settings.go:100`), read via
  `DeploymentRoutingEnabled` (`internal/config/deployment.go:4-7`), and it
  is likewise stripped from project settings (`settings.go:494`), so the
  effective location is the global `~/.reflect/settings.json` (the save path
  `SetGlobalSetting` → `SaveGlobal`, `deployments_ui.go:11-18`). Corrections:
  - `README.md:491-492` — drop the fictitious export; name the global
    settings file.
  - `docs/ECOSYSTEM-CONFIG.md:155` — drop "(also `REFLECT_DEPLOYMENT_ROUTING`)";
    the relay-side `RELAY_DEPLOYMENT_ROUTING` name (line 78) is a real Relay
    env per audit10 and stays, with the reflect-side settings field named.
    The doc remains labelled draft/aspirational; only the fictional-env
    assertion is removed.
  - Adjacent, same mechanism: `docs/user-guide/02-authentication.md:64`
    told users to set `deployment_routing` in `.reflect/settings.json`,
    which `projectSafeSettings` strips; corrected to the global file.
    (Guide 02's existing "there is no `REFLECT_DEPLOYMENT_ROUTING`
    environment variable" sentence and guide 05's identical note are true
    negations and are unchanged.)
- **Repo-root `AGENTS.md` §5** gets the same corrections: field list gains
  `env` (and the filter/timeout/approval fields named in guide 07), the
  "no `env` field" claim is replaced with the allowlist-plus-entries
  semantics, and "Project servers load only after the folder is trusted"
  becomes the unconditional project strip with plugins as the project path.

## Item 2 — Remaining unsnapped byte cuts outside `internal/engine`

Snap helper: `internal/toolsafety.TruncateToUTF8Boundary` (head) and
`TruncateTailToUTF8Boundary` (tail) (`truncate_utf8.go:18,39`). Both are
byte-identical to the old cuts for ASCII and for cuts already on a rune
boundary; worst case ≤3 bytes shorter per cut. `toolsafety` imports only
`env`/`home`/`pathsafe`/`storage`, none of which import the touched
packages, so no cycles (compiler-verified by the full build).

### Named sites snapped

- `internal/features/explain/explain.go:60` — `diffText[:2000]` in
  `/explain` output → head snap.
- `internal/session/lifeboat.go:84` — active-task `t[:280]+"…"` (persisted
  lifeboat JSON) → head snap; `:141` `trimLine` `s[:n]+"…"` → head snap.
- `internal/workspace/setup.go:155` — setup-hook output tail
  `out[len(out)-8192:]` stored in `SetupResult.Output` → tail snap.

### Hand-rolled backoff loops consolidated onto the helpers

Byte-identical for valid UTF-8 (the helpers walk continuation bytes; the
loops trimmed until `utf8.ValidString` held):

- `internal/session/search.go:492` `truncateUTF8` — deleted; its six
  callers (`search.go`, `handover.go`) call the helper directly.
- `cmd/mentions_expand.go:309-312` (`capMentionContent`).
- `internal/daemon/web_document.go:149-152` (`documentPreview.take`;
  also now safe for a non-positive `remaining`).
- `internal/features/eval/coverage.go:478-482` (tail variant →
  `TruncateTailToUTF8Boundary(path, 37)`).
- Fifth instance found by this batch's re-grep:
  `cmd/chat_session_picker.go:227-230` (path tail → tail helper, 17 bytes).

### Additional fixed-count cuts found by the re-grep and snapped

The re-grep covered all of `internal/` outside `internal/engine`
(improve8-D swept engine). Beyond the audit's named sites, these cuts
produce strings that are rendered, persisted, sent, or returned, and can
tear a multi-byte rune:

- `internal/a11y/a11y.go:268` — `oneLine` label cut at 120 bytes.
- `internal/codegraph/codegraph_cgo_query.go:426` — source snippet cut at
  2000 bytes (cgo variant; the nocgo stub has no snippet path).
- `internal/notify/notify.go:127` — notification body cut at 800 bytes.
- `internal/plugin/learn.go:122,144` — learned file content cut at
  `maxFileSize` before entering the advisor prompt (both loops).
- `internal/intelligence/repomap/semantic_search.go:275,290` — returned
  snippet cuts at `maxLen`.
- `internal/intelligence/repomap/depgraph.go:219` — rendered diagram lines
  cut at `maxWidth` (lines contain multi-byte box-drawing runes).
- `internal/intelligence/planner/planner.go:267` — plan filename cut at
  100 bytes (name sanitisation does not strip non-ASCII letters).
- `internal/observability/insights.go:73` — combined transcripts cut at
  50000 bytes before the analysis callback.
- `internal/observability/dashboard.go` — three `line[:width]` layout
  cuts, `id[:10]`, `model[:18]`, and the generic `centerText`/`padRight`
  helpers (snapping inside the helpers keeps their padding arithmetic
  consistent: length is re-measured after the snap).
- `internal/config/credentials_store.go:175` and
  `internal/config/envmanager.go:312,319` — credential/env-value masks:
  head cuts snap via the config package's existing
  `truncateToUTF8Boundary` delegate (`truncate_utf8.go:10`), tail cuts
  (last 4 / last 2 bytes) via the tail helper. ASCII secrets unchanged.
- `cmd/usage.go:86` (`truncateModel`), `cmd/agent_grid.go:146` (pane task
  cut; also no longer panics for a pane width below the cut point) — the
  audit's optional display minors, fixed in the same pass.

### Classification of the remainder (unchanged, with reason)

Re-grep method: every production `[:N]`, `[:ident]`, `[len(x)-N:]` line in
`internal/` outside `internal/engine` (296 lines) plus every
`utf8.ValidString` loop. Categories:

- **Slice-of-slice** — cutting `[]T` results (`out[:MaxMatches]`,
  `lines[:40]`, `nodes[:limit]`, `entries[len-1000:]`, …). Element cuts,
  not string bytes. Safe.
- **Separator-index** — cuts at `strings.Index`/`LastIndex`/`IndexByte`
  results or ASCII delimiters (`rest[:idx]`, `line[:colonIdx]`,
  `goal[:200]`-then-search in `handover.go:158` where the kept prefix ends
  at an ASCII `". "`). The cut lands on a rune boundary of a valid string.
  Safe.
- **Rune-slice** — `[]rune(s)[:n]` conversions (discord/telegram bodies,
  session titles, `textutil`, tool snippets, …). Safe by construction.
- **Rune-index** — `evalloop/compare.go:113` `truncate` iterates
  `range s` and cuts at a rune-start index. Safe.
- **ASCII-domain fixed cuts** — hex digests and hashes (`hash[:12]`,
  `h[:8]`, `uuid...[:8]`), commit-hash prefix (`explain.go:52`), session
  short IDs, digit grouping (`s[:remainder]` over `Sprintf("%d")` —
  `coverage.go:557`, `perf_budget.go:424`, `session/export.go:1046`),
  sanitised slugs (`[^a-z0-9]` replaced before the cut —
  `skill_gate.go:246`, `tool/spec.go:26`), base64 chunks
  (`tui/kitty/kitty.go:69`). Safe: the alphabet is ASCII.
- **Capitalize first-byte pairs** — `name[:1]` upper-cased with `name[1:]`
  rejoined (`summary_helpers.go:414`, `testrunner.go:452`,
  `smart_create.go:634`): identifier-domain inputs, unchanged per the
  improve7-C classification.
- **Internal-only cuts** — `memory.go:144` dedup key (local map key, never
  rendered or persisted), taste-hooks hash-input cut (`hooks.go:93`,
  bytes hashed, never rendered), `tool/encoding.go:40` `[]byte` binary
  probe, streaming-buffer writers (`p[:n]`/`p[:remaining]`/`buf[:room]`
  on `[]byte` — out of the snap class per improve7-C).
- **Validation, not a cut** — `sshworkspace/helper_linux.go:195` rejects
  invalid UTF-8 input; no slicing. Safe.

The ~15 private rune-truncate helpers with per-site ellipsis semantics
(`internal/textutil`, `session` title helpers, tool snippet helpers) are
deliberately not consolidated, per audit10 candidate 5.

## Tests

- Astral/CJK fixtures straddling each snapped cap assert
  `utf8.ValidString` (and the byte bound) at: explain diff output,
  lifeboat active-task and `trimLine`, workspace setup tail (hook script
  emitting >8192 bytes with an astral rune at the boundary), session
  search truncation, mention cap, web-document preview take, coverage
  path tail, session-picker path tail, and the additional sites (a11y
  one-line, notify body, planner filename, semantic-search snippet,
  dashboard padding, config masks, usage model name).
- Settings: a parse test pinning the documented guide-05 array shape
  (loads) against the old object-map shape (errors) using the real
  `Settings` unmarshal — added in `internal/config`.
- Existing suites for every touched package; `go build ./...`, `gofmt`,
  markdownlint (`repo config`) on touched docs.
