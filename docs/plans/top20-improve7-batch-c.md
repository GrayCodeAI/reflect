# Top20 improve7 batch C: rune-safe tool-output truncations + HostEvent CostUSD/TurnID

Base: `main` @ a9523df4. Branch: `feat/improve7-batch-c`.
Source: `/tmp/opencode/top20-audit8.md` candidates 5 and 7.

## Item 1 — Rune-boundary snapping for tool-output truncations (audit8 candidate 5)

### Evidence (at base)

Improve6-D snapped the config prompt cuts (`internal/config/truncate_utf8.go`,
unexported `truncateToUTF8Boundary`) and `toolsafety.TruncateOutput` already
snaps by hand, but sibling model-visible cuts still slice raw bytes and can
tear a multi-byte rune (surfacing as U+FFFD after JSON marshaling):

- `internal/tool/web_fetch.go:99` — `text[:50000]`
- `internal/tool/github.go:102` — `text[:200_000]`
- `internal/tool/powershell.go:127` — both ends: `result[:half]` and
  `result[len(result)-half:]` (the tail cut can start mid-rune)
- `internal/engine/tool_output_spill.go:71` — spill fallback
  `output[:max]` (plus the preview cut at `:54` feeding the same marker)
- `internal/engine/tool_service.go:1132,1138` — the no-splice fallbacks in
  `truncateOutputStructurally`

### Helper layering decision

Verified dependency direction first (`go list` on the four packages):

- `internal/toolsafety` imports only `env`, `home`, `pathsafe`, `storage` —
  it does not depend on `config`, `engine`, or `tool`.
- `internal/tool` already imports `toolsafety` (`safety_reexports.go`);
  `internal/engine` and `internal/config` do not yet, but neither is
  forbidden from doing so (`scripts/check-internal-layer-imports.sh` and
  `internal/testaudit/package_boundaries_test.go` only forbid
  engine/permissions/session/platform/bridge upward imports).

So the single shared implementation lives in `internal/toolsafety` as
exported `TruncateToUTF8Boundary(s, n)` (head cut: at most `n` bytes,
snapped back to a rune boundary; never expands the budget) and
`TruncateTailToUTF8Boundary(s, n)` (tail cut: last at most `n` bytes,
snapped *forward* to the start of the first complete rune in the kept
window). `toolsafety.TruncateOutput`'s hand-rolled loop is replaced by the
helper, and `internal/config`'s `truncateToUTF8Boundary` becomes a thin
delegate to it (same unexported name/signature, so every config caller and
test is untouched). One implementation, no import cycle:
config → toolsafety, engine → toolsafety, tool → toolsafety.

For head-cut call sites that also need the dropped remainder (engine
elision paths), the partition is `kept = TruncateToUTF8Boundary(out, max)`,
`dropped = out[len(kept):]` — post-snap lengths are what byte-count
messages and elision notices are computed from.

### Sites fixed

Listed sites (all now snapped; valid UTF-8 output, `len ≤ cap` preserved):

| Site | Fix |
| --- | --- |
| `web_fetch.go:99` | head snap at 50000 |
| `github.go:102` | head snap at 200_000 |
| `powershell.go:127` | head snap + tail snap (kept window start snapped forward) |
| `tool_output_spill.go:54` preview | head snap; elision verdict computed over `output[len(preview):]` |
| `tool_output_spill.go:71` `truncateToolOutput` | partition at snapped boundary |
| `tool_service.go:1132,1138` fallbacks | partition at snapped boundary |

Additional direct string byte-cuts found by the sweep below and fixed the
same way (ASCII output is byte-identical; only mid-rune cuts change):

| Site | Fix |
| --- | --- |
| `internal/tool/lsp.go:949` diagnostics `result[:10000]` | head snap |
| `internal/tool/smart_commit.go:352` prompt diff `[:3000]` | head snap |
| `internal/tool/smart_commit.go:420` subject `[:maxLen]` | head snap |
| `internal/tool/agent.go:187` envelope summary `[:200]` | head snap |
| `internal/engine/tool_service.go:1199` belief `contentSummary[:200]` | head snap |
| `internal/engine/tool_output_spill.go:46` tool-call `id[:12]` (filename) | head snap |
| `internal/tool/grep.go:241` `grepPreview` hand loop | replaced by helper (already correct) |

### Sweep classification (internal/tool + engine tool_service/spill)

Every byte-cut site from `grep` over `internal/tool` and
`internal/engine/tool_service.go`/`tool_output_spill.go`, classified:

- **Separator-index cuts — safe, unchanged.** Cut index comes from
  `strings.Index`/`IndexByte`/`IndexAny` of an ASCII delimiter or a
  regexp match span (rune-aligned by construction): `refactor.go:977`
  (`'\n'`), `import_organizer.go:338,346`, `auto_import.go:848`,
  `sql.go:249` (ASCII-letter scan), `git_commit.go` subject/type,
  `smart_commit.go:321`, `lsp.go:866`, `spec.go:904` (`firstLine`),
  `commitlint.go`, `pr_generator.go` colon cuts, `git_config.go`,
  `impact.go:507`, `file_edit.go:244` (match index into folded content),
  `smart_create.go:621`, `backup.go:176`, `test_fixtures.go`.
- **Rune-slice cuts — already rune-safe, unchanged.** `[]rune(s)[:n]`:
  `refactor.go:981`, `browser.go:342`, `task_control.go:366`,
  `bash_ast.go:666,698`, `commitlint.go:251,281`, `pr_generator.go`
  titles/subjects.
- **Line/element slice cuts — safe, unchanged.** `[]string`/`[]T` prefix
  or last-N: `codegraph.go:492`, `smart_reader.go`, `spec_ground.go`,
  `outline.go`, `code_match_*.go` snippet lines, `pr_generator.go:236`.
- **`slugify` `s[:40]` (spec.go:26) — safe.** Input is pre-filtered to
  `[a-z0-9-]` by regex, so the cut can never split a rune.
- **`IsBinaryData` `check[:8192]` (encoding.go:40) — safe.** `[]byte`
  probe for NUL, never emitted.
- **Capped byte writers — not string cuts, unchanged.**
  `bash.go:153` `limitedWriter` and `project_verify.go:327`
  `boundedCommandOutput` cap a byte stream mid-flight (a rune may span
  write chunks, so per-write snapping would be wrong); the over-limit
  cases are re-snapped downstream by engine normalization. Same for
  `app_verify.go:201` `logCapture.tail` (`[]byte` ring; consumers go
  through `verifyloop.Snippet`, which rune-converts).
- **`capitalize` `s[:1]` (smart_create.go:634) — left alone.** First-rune
  casing of identifiers, not an output byte-cap cut; out of this class.
- **Engine structural probes — safe.** `tool_service.go:1122,1135`
  `output[:maxChars]` is only a search window for `LastIndex("\n")`; the
  emitted cut is at the newline (an ASCII boundary). The function gains
  a `len(output) <= maxChars` guard so the probe can never panic.
- `tool_output_spill.go:46` id cut is listed under "fixed" above.

### Tests

- `toolsafety`: head/tail helper tables (astral 4-byte and CJK 3-byte
  fixtures landing 1–3 bytes into a rune), `utf8.ValidString` + length
  assertions; `TruncateOutput` delegation covered by existing tests.
- `internal/tool`: web_fetch/github cut arithmetic via the helper with
  mid-rune caps (50000/200000 fixtures), PowerShell head+tail fixture
  asserting valid UTF-8 and exact snapped head/tail — PowerShell is
  exercised through an extracted `truncatePowerShellOutput` seam so the
  test does not need a `pwsh` binary. LSP/smart-commit/agent summary
  cuts asserted valid UTF-8 on astral fixtures landing mid-rune.
- `internal/engine`: `truncateToolOutput` and
  `truncateOutputStructurally` fallbacks assert valid UTF-8, post-snap
  kept length, and that the dropped remainder fed to the elision marker
  starts at the snapped boundary (size notices exact).

## Item 2 — Populate HostEvent.CostUSD; resolve TurnID (audit8 candidate 7)

### Evidence (at base)

- `HostEvent.CostUSD` (`host_events.go:47`) and `HostEvent.TurnID`
  (`:35`) are never assigned in production (only the struct definition).
- The per-request cost delta already exists:
  `recordStreamUsage` computes `requestCost := Total() - costBefore`
  (`stream_usage.go:88-90`) and sinks it to the cost tracker and usage
  ledger (`:92-114`), but returns nothing; all four stream call sites
  (`stream.go:657,675,698,776`) discard it. Improve6-C's cached-tokens
  plumbing is the pattern to mirror: span tag at `stream.go:882`,
  `atoiTag` + constructor param in oteltrace, `omitempty` wire field.
- `cost_usd` is already on the span-exporter allowlist
  (`span_exporter.go:23`); `turn.id` is allowlisted there too but no code
  ever sets that tag.

### CostUSD decision

- `recordStreamUsage` returns the `requestCost` delta (`0` for nil/empty
  usage and for unpriced models). Existing test callers that ignore the
  return keep compiling (Go permits discarding returns at statement
  call sites).
- `stream.go` accumulates the deltas into a per-iteration `turnCostUSD`
  (declared next to `loopSpan`, so streaming partials, the done event,
  the thinking-only fallback, and the estimated-usage fallback all add
  into the same span; the retry reset does not clear it, since a failed
  attempt's spend was really incurred). At span end it tags
  `cost_usd` with `strconv.FormatFloat(turnCostUSD, 'f', -1, 64)` when
  positive, beside the token tags.
- oteltrace: add `atofTag` beside `atoiTag` (rejects invalid, negative,
  NaN, and Inf values) and a `costUSD float64` parameter on
  `TurnEndedEvent` (after `cachedTokens`, before `status`) that sets
  `HostEvent.CostUSD`. Zero stays off the wire via `omitempty`.

### TurnID decision: delete

Verified before deciding, per the audit's lean:

- There is **no session-scoped monotonic turn counter on `Session`**
  (field scan of `session.go` — none exists).
- The only readily available counters are unsound as identity:
  `turnCount` (`stream.go:281`) resets on every `Stream()` call, so the
  same turn id would recur for every user prompt in a session; and
  `journalTurn` (`stream.go:285-330`) is a *local* re-derived from the
  attached journal — it stays `0` for nil-journal sessions and restarts
  when a message-only restore seeds a fresh journal
  (`session.go:1214`), colliding across turns of one persisted session.
- Minting a new Session-field counter would reset whenever a new
  Session object is built for the same persisted session id (daemon
  mints per request), reproducing the same collision class. A sound
  source needs persisted state, which is out of scope/product territory.

So: delete the `TurnID` field from `HostEvent` (it has no constructor
parameter today, and no reader anywhere in the tree), and remove the
dead `"turn.id"` entry from the span-exporter allowlist. Documented here
and at the struct. If a persisted session turn sequence is ever added,
the field can return with a real source.

### Tests

- `recordStreamUsage` returns the exact delta (registered live pricing),
  `0` on nil/empty usage.
- Engine fake-emitter streamed turn with registered pricing:
  `turn.end` carries `CostUSD` equal to the ledger delta, including the
  two-usage-events accumulation case; token assertions unchanged.
- oteltrace: `cost_usd` span tag flows to `turn.end` (`0.0123` exact);
  absent/invalid tag → `0`; raw JSONL contains no `turn_id` key and no
  `cost_usd` key when zero/unset.

## Out of scope

- Capped byte-stream writers and the `logCapture` ring (see classification).
- `capitalize` first-rune casing.
- Any new persisted turn-sequence state, emitter gating, or content policy.
- Orphan duplicate families (audit8 candidate 6, separate batch).
