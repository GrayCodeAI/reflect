# Top20 improve5 batch C: offer UTF-8 LSP position encoding

Base: `main` @ 11831857. Branch: `feat/improve5-batch-c`.
Source: `/tmp/opencode/top20-audit6.md` candidate 3 (audit5 below-the-cut item,
re-verified still open at base).

## Problem

`internal/lsp/encoding.go` offered only UTF-16 (`OfferedPositionEncodings`),
and negotiation honored a server declaration only if offered, so a UTF-8-only
server was silently forced onto the spec-default UTF-16. The format path
already followed the negotiated encoding
(`internal/lsp/format.go` `FormatFile` → `client.PositionEncoding()`), but
the rename path in `internal/tool/lsp.go` hardcoded UTF-16 at every
conversion site (`positionOffset`/`utf16ColumnToByteOffset`,
`oldNameFromRange`, `findSymbolPosition`'s UTF-16 column, and the
`applyWorkspaceEdit` application of the returned `WorkspaceEdit`). Offering
UTF-8 without threading it through those sites would mis-splice rename edits
on astral/non-ASCII lines instead of erroring, so this item converts every
site first-class and only then extends the offer.

## Decision: preference order `["utf-16", "utf-8"]` (UTF-16 first)

Per LSP 3.17, `general.positionEncodings` is the client's preference order
and the server picks the first encoding it supports. UTF-8 is listed first
**only if every consumer converts via the negotiated encoding**; the site
inventory below shows two passthrough classes that do not convert — they
carry the negotiated unit by construction:

1. **Tool-input columns forwarded to the server** (`GotoDefinition`,
   `FindReferences`, `PrepareRename`, `Rename`): the `LSP` tool's 1-based
   `column` input is forwarded verbatim. Its de-facto unit to date is
   UTF-16 (the only encoding ever offered, and the unit
   `findSymbolPosition` fed into the same variable).
2. **Displayed server columns** (`formatServerDiagnostics/Locations/Symbols`
   print `Character+1`): the server sent those numbers in the negotiated
   unit, so the display is already in negotiated units with no local
   conversion to make. No splice risk, but the unit a reader sees follows
   negotiation.

Consequences:

- Offering `["utf-16", "utf-8"]` keeps every dual-support server (the
  common case, e.g. gopls-class servers) on exactly today's behaviour:
  negotiated UTF-16, identical input/display units. UTF-8 is negotiated
  only by servers that cannot do UTF-16 — precisely the servers today
  forced onto a UTF-16 they may not implement. For those, all splicing
  sites now follow the negotiated UTF-8, and the passthrough sites are
  self-consistent (displayed columns and accepted input columns share the
  negotiated unit, so a column read from diagnostics can be fed back).
- Offering `["utf-8", "utf-16"]` would silently re-unit the two passthrough
  classes for every dual-support server. Rejected.
- Servers ignoring the capability (no declaration, unknown declaration, or
  a declaration that was not offered such as `utf-32`) still negotiate the
  spec default UTF-16. Conversion always follows the **negotiated** (or
  defaulted) encoding via `client.PositionEncoding()` /
  `NormalizePositionEncoding`, never the offered list.

Tool column contract (now stated in the schema description): the 1-based
`column` input and the columns in `file:line:col` output are in the
negotiated encoding's units — UTF-16 in the common case, a byte column
when a UTF-8-only server negotiated UTF-8. For ASCII prefixes (the
overwhelmingly common case) all units coincide. The `symbol` auto-locate
path needs no column from the caller and is exact under either encoding
because it is recomputed inside the Execute closure (below).

## Site inventory (every `Character`/column site, classified)

Classes: **converted** = local bytes ↔ server column translation via the
negotiated encoding; **passthrough** = the number already lives in
negotiated units end-to-end (no translation possible or needed);
**fallback** = spec-default UTF-16 when nothing was negotiated;
**n/a** = no position data. "Before" is `main` @ 11831857.

### `internal/lsp/encoding.go`

| # | Site | Before | Class / after |
| --- | --- | --- | --- |
| 1 | `OfferedPositionEncodings` (:26) | `[utf-16]` only | Offer list → `["utf-16","utf-8"]` (decision above) |
| 2 | `NormalizePositionEncoding` (:32) | `""`/unknown → UTF-16; utf-8/utf-32 preserved | **fallback**, unchanged |
| 3 | `NegotiatePositionEncoding` (:59) | honors declared iff offered, else UTF-16 | **converted** by negotiation; honors `utf-8` once offered; `utf-32`/unknown still → UTF-16 (**fallback**) |
| 4 | `positionEncodingFromInitializeResult` (:72) | missing/null/garbage → UTF-16 | **fallback**, unchanged |
| 5 | `ColumnToByteOffset(line,col,enc)` (:97) | generic: utf-8 branch is byte identity with rune-boundary rejection, utf-16 snaps mid-surrogate forward, utf-32 rune walk | **converted** helper, unchanged |
| 6 | `UTF16Length` (:142) | UTF-16-only length | kept; new `EncodedLength(s,enc)` is the generic form (utf-8 = `len(s)`, utf-32 = rune count) |
| 7 | `unitName` (:44) | error-message naming | raw naming only, unchanged |

### `internal/lsp/client.go`

| # | Site | Before | Class / after |
| --- | --- | --- | --- |
| 8 | `Position.Character` (:46) | wire field | unit = negotiated by definition; n/a |
| 9 | `LSPClient.positionEncoding` + `PositionEncoding()` (:92,:98) | zero/`""` → UTF-16 via `NormalizePositionEncoding` | **converted** source of truth, unchanged |
| 10 | `initializeParams` (:109) | builds offer from `OfferedPositionEncodings()` | raw → follows #1 automatically; stale "UTF-16 only" comment fixed |
| 11 | `NewLSPClient` (:172) | captures negotiated encoding from initialize result | **converted**, unchanged |
| 11a | `readLoop` pending dispatch (:231) | response id decoded as `float64`, pending keyed by `int64` → lookup always missed, every response dropped | **fixed here**: integral ids normalized to `int64` before lookup (see "Load-bearing bug" below); required for any negotiated-encoding traffic at all |
| 12 | `GotoDefinition` (:396), `FindReferences` (:416) | send caller-supplied `char` verbatim | **passthrough**: caller (tool) supplies negotiated-unit columns per the column contract |
| 13 | `PrepareRename` (:448), `Rename` (:464) | send caller-supplied `char` verbatim | **passthrough**, same contract (auto-located positions are converted by the caller, tool #30) |
| 14 | `Diagnostics` (:374), `DocumentSymbol` (:433) | return ranges in negotiated units, no local conversion | **passthrough**; display sites in tool format them raw |
| 15 | `DidOpen`/`DidClose` | no positions | n/a |

### `internal/lsp/format.go`

| # | Site | Before | Class / after |
| --- | --- | --- | --- |
| 16 | `FormatFile` (:90) `ApplyTextEditsWithEncoding(..., client.PositionEncoding())` | already threaded | **converted** already; fake-server UTF-8 regression test added |
| 17 | `ApplyTextEdits` (:124) | hardcodes UTF-16; production callers: none (grep — tests only) | kept as documented spec-default wrapper; stale "only encoding offered" comment corrected. Production callers must use `ApplyTextEditsWithEncoding` |
| 18 | `ApplyTextEditsWithEncoding` (:130) sort by `(Line, Character)` (:142) | descending application order | **converted** via `positionOffset(enc)`; the sort itself is encoding-safe (column order is monotonic in byte offset within a line under every encoding) |
| 19 | `positionOffset(lines,pos,enc)` (:187) | `ColumnToByteOffset(...,enc)` | **converted**, unchanged |

### Other `internal/lsp` files

| # | Site | Class / after |
| --- | --- | --- |
| 20 | `lsp.go` legacy `ServerManager`/`Client.Start` (:92): sends `initialize` with **empty** capabilities (offers nothing → spec-default UTF-16), exposes raw `Request`, zero production callers (grep: tests only) | **raw/legacy — untouched.** Adding an offer there without negotiation capture would recreate the bug class this item removes; it has no position-producing/consuming APIs |
| 21 | `manager.go`, `transient.go`, `config.go`, `env.go`, `proctree*.go` | grep for `Character`/`column`/`PositionEncoding`: no position sites. n/a |

### `internal/tool/lsp.go` (+ `refactor.go`)

| # | Site | Before | Class / after |
| --- | --- | --- | --- |
| 22 | `LSPInput.Column` (:29) + schema description (:51) | unit unstated (de-facto UTF-16) | **passthrough contract** made explicit in the schema description: negotiated units (UTF-16 common case; byte column under negotiated UTF-8) |
| 23 | `executeLanguageServer` (:107) → `GotoDefinition` (:141), `FindReferences` (:145) `line-1, column-1` | forwarded verbatim | **passthrough** per #22; no numeric conversion (the input column *is* in negotiated units by contract) |
| 24 | `formatServerDiagnostics` (:169), `formatServerLocations` (:181), `formatServerSymbols` (:193): print `Character+1` | raw | **passthrough**: values already in negotiated units; display-only, never spliced. Pinned by fake-server diagnostics test under both encodings |
| 25 | `executeRename` (:251) `applyWorkspaceEdit(ctx, outcome.Edit)` | application assumed UTF-16 | **converted**: passes `outcome.Encoding` |
| 26 | `lspRenameEdits` pre-client `findSymbolPosition` (:302) | computed a UTF-16 column before any client existed, fed to `PrepareRename`/`Rename` | **converted (fix)**: auto-locate moved inside the Execute closure; the column is computed with the negotiated encoding |
| 27 | closure `PrepareRename` (:318) / `Rename` (:325) | `line-1, column-1` | explicit columns: **passthrough** (#22); auto-located columns: **converted** (#26) |
| 28 | closure `oldNameFromRange(text, prepare)` (:322) | range→text via UTF-16 `positionOffset` | **converted (fix)**: gains the negotiated encoding |
| 29 | `lspRenameOutcome` | carried no encoding | new `Encoding` field, captured from `client.PositionEncoding()` at closure entry (per attempt, so a crash-retry re-negotiation wins correctly) |
| 30 | `summarize` (:345), `formatRenamePreview` (:372) | counts/labels only | n/a (no positions) |
| 31 | `applyWorkspaceEdit` (:398, :433) + callers `lsp.go:251`, `refactor.go:937` | applied returned edits as UTF-16 | **converted (fix)**: signature gains `enc lsp.PositionEncoding`; both production callers pass `outcome.Encoding`; `refactor.go` rename-symbol path included. No default-encoding wrapper left in this package — forgetting `enc` is a compile error |
| 32 | `applyTextEdits` (:459) → `positionOffset` (:470,:474) | UTF-16 | **converted (fix)**: gains `enc` |
| 33 | tool `positionOffset` (:515,:529) via `utf16ColumnToByteOffset` (:542) | hardcoded `PositionEncodingUTF16` | **converted (fix)**: calls `lsp.ColumnToByteOffset(line, pos.Character, enc)` directly; `utf16ColumnToByteOffset` deleted. CRLF trim is byte-level and encoding-independent, unchanged |
| 34 | `oldNameFromRange` (:549) → `positionOffset` (:557,:561) | UTF-16 | **converted (fix)**: gains `enc` (zero-range equality check is unit-independent) |
| 35 | `findSymbolPosition` (:574,:589) `utf16Length(prefix)+1` | UTF-16 column | **converted (fix)**: gains `enc`; column = `lsp.EncodedLength(prefix, enc)+1` (UTF-8: byte length+1; UTF-32: rune count+1). `utf16Length` wrapper deleted |
| 36 | `pathFromFileURI` (:601) | URI→path | n/a |
| 37 | codegraph fallbacks `lspDefinition`/`lspReferences`/`lspImplementations`, shell-out `lspDiagnostics` | line numbers / external tool output only | n/a (no LSP positions) |
| 38 | `refactor.go:937` `renameSymbol` applies `outcome.Edit` | UTF-16 assumption via #31 | **converted (fix)** with `outcome.Encoding` |
| 39 | `lsp_format_hook.go:26` `mgr.FormatFile` | already negotiated in `internal/lsp` (#16) | **converted**, unchanged; regression-covered |

After this change, `grep -n "UTF16\|utf16" internal/tool/lsp.go` returns no
conversion sites — the only UTF-16 references left in the rename path are
comments naming the fallback.

## Approach

1. `internal/lsp/encoding.go`: offer `["utf-16", "utf-8"]` with the
   preference rationale in the doc comment; add `EncodedLength(s, enc)`.
2. `internal/lsp/client.go` / `format.go`: comment corrections only
   (offer list and the spec-default `ApplyTextEdits` wrapper).
3. `internal/tool/lsp.go`:
   - `lspRenameOutcome.Encoding` captured as `client.PositionEncoding()`
     at the top of the `mgr.Execute` closure in `lspRenameEdits`.
   - Symbol auto-location moves inside the closure, recomputed with the
     negotiated encoding (`findSymbolPosition(text, symbol, enc)`); the
     resolved 1-based line/column are captured back out for the
     no-edits error message. Explicit line/column inputs keep the
     negotiated-unit passthrough contract (#22).
   - `oldNameFromRange`, `positionOffset`, `applyTextEdits`,
     `applyWorkspaceEdit` all gain an explicit `enc` parameter threaded
     from the outcome; both production callers of `applyWorkspaceEdit`
     (`executeRename`, `refactor.go` `renameSymbol`) pass
     `outcome.Encoding`. The `utf16ColumnToByteOffset` and `utf16Length`
     wrappers are deleted.
   - `findSymbolPosition` gains `enc` and uses `lsp.EncodedLength`.
   - Schema `column` description states the negotiated-unit contract.
4. `internal/tool/refactor.go`: pass `outcome.Encoding` at :937.

Explicit columns are deliberately **not** re-interpreted as UTF-16 and
converted: converting them would require treating the tool input as
UTF-16 while displayed columns (passthrough #24) are in negotiated units,
breaking the display→input round-trip under UTF-8. Passthrough-under-
negotiated-unit is the coherent contract, and UTF-16-first preference
keeps it identical to today for dual-support servers.

## Tests

- **Negotiation matrix** (`internal/lsp/encoding_test.go`, updated):
  declared `utf-8`/`UTF-8`/`" utf-8 "` → utf-8; `utf-16` → utf-16;
  `""` (server ignored capability), `utf-32` (not offered), `bogus`
  (unknown) → spec-default utf-16 — for both `NegotiatePositionEncoding`
  and `positionEncodingFromInitializeResult`. `initializeParams` wire
  offer pinned to exactly `["utf-16","utf-8"]`.
- **`EncodedLength`** unit coverage under all three encodings on the
  astral fixture.
- **Rename end-to-end under both encodings** (`internal/tool`): a fake
  LSP server subprocess (re-exec of the test binary, the
  `internal/mcp` precedent) that declares a configurable encoding in
  `initialize`, speaks that encoding (UTF-16 when it declares none), and
  *validates* the position it receives — it only returns a rename edit
  when the `prepareRename`/`rename` position lands on the target symbol
  in its own encoding. Fixture `x := "𝄞"; alpha = 1` (alpha at UTF-16
  col 12 / byte col 14, 1-based) exercises both directions: the outbound
  auto-located column must be in negotiated units (#26) and the returned
  UTF-8 range must splice at byte offsets on application (#31–#33). Run
  for declared `utf-8`, declared `utf-16`, and undeclared (→ UTF-16);
  asserts `outcome.Encoding`, the applied file content, and (via the
  fake server's validation) the outbound column.
- **`applyTextEdits`/`applyWorkspaceEdit` under UTF-8** (unit): astral
  fixture edits in UTF-8 ranges splice correctly; existing UTF-16 cases
  pass explicit UTF-16 and are unchanged.
- **`findSymbolPosition` per encoding**: same fixture → UTF-8 col 14,
  UTF-16 col 12, UTF-32 col 11.
- **Format regression** (`internal/lsp`): fake-server `FormatFile` with a
  server declaring UTF-8 whose formatting edit (in UTF-8 units) follows
  an astral character applies correctly; UTF-16-declaring server case
  unchanged.
- **Diagnostics display** (`internal/tool`, fake server): a diagnostic
  at `alpha` displays col 14 under UTF-8 and col 12 under UTF-16 —
  pinning the passthrough #24 contract.

## Load-bearing bug found by the fake-transport tests (fixed here)

Building the scripted fake server exposed a pre-existing transport bug
that made the whole `internal/lsp` request/response path inoperable:
`LSPClient.call` registers pending channels under `int64` request ids,
but `readLoop` decoded the response id through `interface{}` JSON
decoding, yielding `float64`. As `interface{}` map keys `float64(7)` and
`int64(7)` are different keys, so **every** response lookup missed, the
response was dropped, and `initialize` (like every other request) timed
out after 30s against any server. No pre-existing test could see this:
none completed a real handshake (real-server tests are absent; the
format tests use unknown-extension/cancelled-context paths). The fix
normalizes integral floating-point ids back to `int64` in `readLoop`
before the pending lookup (`internal/lsp/client.go`), pinned by
`TestLSPClientReadLoopDispatchesNumericID` and by the fake-server
integration tests below, all of which failed with 30s `initialize`
timeouts before the fix and pass in ~0.03s per case after it. The legacy
`internal/lsp/lsp.go` client (#20) has its own raw `Request` path and is
unchanged.

## Verification

- `go build ./...`
- `go test ./internal/lsp/ ./internal/tool/ -run 'LSP|Format|Rename'`
  (plus the full `internal/lsp` package)
- `gofmt -l` on touched files

## Out of scope

- Legacy `internal/lsp/lsp.go` `ServerManager` (#20): zero production
  callers, no position APIs; left on the spec-default UTF-16 it already
  effectively uses.
- Offering UTF-32: not offered (rare server support); a server declaring
  it negotiates the UTF-16 fallback, correctly per its unoffered status.
- Converting displayed/input columns to a canonical unit (bytes/runes):
  rejected for this item (#22/#24 passthrough contract); would change
  output for dual-support servers for no splicing benefit.
- `UTF16Length` removal: kept as an exported helper (still used by
  `EncodedLength`'s UTF-16 branch and existing tests).
