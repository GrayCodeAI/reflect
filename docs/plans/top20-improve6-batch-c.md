# Top20 improve6 batch C: oteltrace attribution leftovers + LSP column-unit labeling

Base: `main` @ 343e8051. Branch: `feat/improve6-batch-c`.
Source: `/tmp/opencode/top20-audit7.md` candidates 4 and 8.

## Item 1 — Oteltrace attribution leftovers (audit7 candidate 4)

### Evidence (at base)

- `HostEvent.CachedTokens` exists (`internal/observability/oteltrace/host_events.go:45`,
  `cached_tokens,omitempty`) and `cached_tokens` is on the span-exporter
  allowlist (`span_exporter.go:23`), but it is never assigned anywhere.
  `TurnEndedEvent` (`host_events.go:196-199`) has no cached-tokens parameter,
  `emitEndedSpanEvent` (`spans.go:86-88`) forwards only the
  `prompt_tokens`/`completion_tokens` span tags, and the stream tags only
  those two (`internal/engine/stream.go:878-879`) even though
  `lastUsage.CacheReadTokens` is in hand at that site.
- The session span is tagged with a timestamp, not a session id:
  `stream.go:209` passes `fmt.Sprintf("%d", sessionStart.UnixNano())` as the
  `sessionID` argument to `StartSessionSpan`, which stores it under the
  `session.id` tag (`spans.go:36-40`). The real id is available via
  `s.SessionID()` (`internal/engine/execution_graph_observations.go:117-120`),
  already used for the agent-loop span at `stream.go:549`.

### Decision

- Cached tokens: at the turn-end site in `stream.go`, tag `cached_tokens`
  from `lastUsage.CacheReadTokens` (inside the existing `lastUsage != nil`
  guard, alongside prompt/completion). Thread it through
  `emitEndedSpanEvent` via `atoiTag(span, "cached_tokens")` and extend
  `TurnEndedEvent` with a `cachedTokens int` parameter (after
  `completionTokens`, before `status`) that sets `HostEvent.CachedTokens`.
  The wire field already exists with `omitempty`, so a zero/absent count
  stays off the wire exactly as today.
- Session id: pass `s.SessionID()` at `stream.go:209` (empty before a persist
  id is assigned is the same accepted state as the agent-loop span).
  Preserve the start timestamp under its own key rather than as the id:
  `StartSessionSpan` additionally tags `session.start_unix_nano` from the
  span's `StartTime`, and that key joins the span-exporter allowlist next to
  `session.id`. No caller signature changes for `StartSessionSpan`.
- Content-safety unchanged: only integer counts and the session persist id
  travel; the emitter stays Noop-gated and `emitEndedSpanEvent` still derives
  everything from span tags.

### Tests

- oteltrace: the ended-event capture test sets a `cached_tokens` span tag and
  asserts `turn.end` carries it; a `StartSessionSpan` test asserts
  `session.id` is the real id and `session.start_unix_nano` is a separate,
  numeric tag.
- engine: a full streamed turn with `CacheReadTokens` in the fake client
  usage emits `turn.end` with `CachedTokens` set (fake-emitter capture), and
  the recorded `session` span's `session.id` tag equals `sess.SessionID()`.

## Item 2 — LSP column-unit labeling (audit7 candidate 8)

### Evidence (at base)

- `executeLanguageServer` (`internal/tool/lsp.go:128-160`) forwards the
  caller's 1-based column verbatim and displays the server's `Character+1`
  verbatim in `formatServerDiagnostics` (`:174`), `formatServerLocations`
  (`:186`, definitions + references), and `formatServerSymbols` (`:198`),
  under a comment stating values are displayed verbatim (`:129-133`). The
  negotiated encoding is in hand at every call site via
  `client.PositionEncoding()` but is not threaded into the formatters, so a
  UTF-8-only server's byte column (e.g. 14) is indistinguishable from a
  UTF-16 unit column (12) on the astral fixture.
- The input column schema (`lsp.go:51`) already states the negotiated-unit
  contract and that result columns use the same units, but does not mention
  any display-time labeling.

### Decision

- Thread `client.PositionEncoding()` into the three `formatServer*` helpers.
  A small `columnUnitSuffix` helper returns `" (columns in utf-8 bytes)"`
  only when the normalized negotiated encoding is UTF-8; it is appended to
  the header line of non-empty results (`## Diagnostics`,
  `## Definitions`/`## References`, `## Symbols`). UTF-16 (the default,
  including the empty/zero encoding) and UTF-32 negotiated values produce
  no suffix, so UTF-16 output, empty results (`No diagnostics found.` etc.),
  and all existing goldens stay byte-identical. Explicit input columns keep
  the passthrough contract — this is labeling, not conversion.
- Extend the `column` schema description to mention the display suffix for
  UTF-8-negotiated results, so the model-visible contract matches the output.
- Codegraph-fallback and `MCPLSP` stub displays are out of scope: they print
  line numbers only or echo caller input, with no negotiated encoding.

### Tests

- Fake-server diagnostics under both encodings (`lsp_encoding_test.go`):
  UTF-8 carries the suffix (and the byte column), UTF-16/default output is
  byte-identical to the pre-change golden with no suffix.
- Direct formatter tests for diagnostics/locations/symbols: UTF-8 → suffix
  present; UTF-16, empty encoding, and UTF-32 → byte-identical to the
  unsuffixed form; empty inputs unchanged under every encoding.
- Schema description asserts the suffix mention.

## Out of scope

- Converting displayed or input columns between encodings (passthrough stands).
- `HostEvent.TurnID` / `CostUSD` population (no cheap per-turn source; audit7
  below-the-cut).
- Orphan `oteltrace.SessionTrace` / unused `SafeSpanExporter` wiring
  (audit7 below-the-cut hygiene bundle).
- Any emitter gating or content-safety policy change.
