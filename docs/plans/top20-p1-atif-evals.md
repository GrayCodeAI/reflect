# P1-10: OTel + ATIF + publishable evals

Status: Implemented (tests pass in this branch; see Verification)
Source: report `reports/Top harness features for Reflect.md` P1-10 + G40/G41/G42; Harbor [ATIF](https://docs.harborframework.com/agents/atif), [regrade](https://docs.harborframework.com/jobs/regrade); Claude [observability](https://code.claude.com/docs/en/agent-sdk/observability); Qwen per-version discipline
Existing: CPU-only stale `docs/BENCHMARKS.md` (pinned to `b157aaa4`); 3-case evalloop (`internal/features/evalloop/cases/`); ATIF absent (audit §8 grep `task.toml`/`ATIF`: no hits); OTel seams already present — `internal/observability/oteltrace` in-memory `Tracer`, env-gated network SDK (`REFLECT_ENABLE_TELEMETRY=1`, `InitOTelSDK`), `StartToolSpan`/`StartAgentLoopSpan`/`EndSpanWithError` helpers, and `go.opentelemetry.io/otel{,/sdk}` v1.47 already in `go.mod`
Decision: Adopt-host (G40+G41+G42); LLM span fields remain Relay-enriched (none invented here). Concepts only — Harbor's format is reimplemented from its public specification; no Harbor code copied.

## ATIF version pin + fetch evidence

- **Pinned exporter version: `ATIF-v1.8`** (`atif.PinnedVersion` in `internal/atif/atif.go`). Reflect's exporter emits only this version.
- Fetch evidence (2026-12-10, implementation session): `https://docs.harborframework.com/agents/atif` states "Harbor's current format is `ATIF-v1.8`" and lists top-level fields (`agent`, `steps`, `session_id`, `trajectory_id`, `final_metrics`, `subagent_trajectories`, `extra`), sequential step IDs from 1, and that "Harbor accepts `ATIF-v1.0` through `ATIF-v1.8`" (v1.8 adds audio parts; v1.7 adds embedded subagents/`llm_call_count`).
- The ATIF RFC (fetched from `harbor-framework/harbor` `rfcs/0001-trajectory-format.md`, changelog v1.8) defines the step/tool-call/observation/metrics shapes implemented here.
- Drift handling (report Risks): the validator accepts the documented v1.0–v1.8 range for interchange, rejects v1.9+ and malformed shapes, and the exporter always emits v1.8. If Harbor ships v1.9, bump `PinnedVersion` deliberately — do not silently emit it.

## Scope delivered

1. **OTel host-event emitter** (`internal/observability/oteltrace/host_events.go`, `span_exporter.go`):
   - `HostEvent` has no content fields by construction (no prompts, tool args/results, paths from tool input, or error text). Allowed: ids, tool name, approval decision, compaction strategy, categorical status/error-kind, durations, token counts, model/provider.
   - Kinds: `turn.start/end`, `tool.start/end`, `approval`, `compaction`, `error`, with helpers (`ToolStartedEvent` accepts-and-ignores tool args; `ErrorEvent` keeps only `CategorizeError`).
   - Wired into existing seams: `StartAgentLoopSpan` → turn.start, `StartToolSpan` → tool.start, `EndSpanWithError` → error (kind only, unlike the redacted in-memory tag).
   - Env-gated, **off by default, no network default**: `REFLECT_OTEL_FILE=<path>` (JSONL, 0600) or `REFLECT_OTEL_STDOUT=1`. `REFLECT_ENABLE_TELEMETRY=1` alone does not enable it (that flag still gates only the network OTLP path). Wired in `cmd/reflect/main.go`.
   - Dependency decision: `go.opentelemetry.io/otel` + SDK were already direct deps, so no new module was added. For file/stdout export we implement `JSONLEmitter` (minimal OTLP-JSON-style span records behind the `Emitter` interface) and `SafeSpanExporter`, an `sdktrace.SpanExporter` that drops every non-allowlisted attribute — avoiding new exporter modules and any network output by default.
2. **ATIF export/import** (`internal/atif/*`, `cmd/eval_atif.go`):
   - `reflect eval export --session <id>|--transcript <transcript.json> [-o file]` converts messages/tool calls/results/metrics to pinned ATIF-v1.8 JSON, validated before writing.
   - `reflect eval import-seed <trajectory.json> [--session-id]` loads the conversation into a new session and warns: **files/artifacts from the original run were not restored (conversation only)**.
   - Multimodal non-text parts are counted in step `extra`, not emitted as fake file references.
3. **Harbor-style trial dirs + regrade** (`internal/features/evalloop/{trial,scorer,regrade}.go`): each trial now also records `config.json` (model/provider/task-hash/repro-hash/ATIF version pinned), `trajectory.json` (ATIF-v1.8), `artifacts/<file>`, and `verifier-result.json`; legacy `result.json`/`transcript.json`/`events.json`/`<file>.txt` paths are preserved and the 3 existing cases still pass.
   - `reflect eval regrade <trial-dir>` re-runs the verifier on recorded artifacts **without an agent**; a tampered artifact fails and `artifact_changed` is recorded.
4. **Scorer interface + publishable results**: `Scorer func(ctx, ScoredInput) (Score, error)` (`Score` = numeric score + gates); `VerifierScorer` wraps the existing host grader. `reflect eval loop` writes `results.md` (commit-pinned header via build VCS info; "unknown" for `go run` builds) alongside `summary.json`.
5. **No SWE-bench claims.** Results tables/reporting describe only Reflect's own scripted/case trials. `docs/BENCHMARKS.md` CPU numbers are marked stale (measured at `b157aaa4`, not re-run here) rather than re-pinned to a commit that never produced them.

## Verification

- `go build ./...` — clean.
- `go test ./internal/atif/ ./internal/observability/oteltrace/` — pass (ATIF validator accept/reject incl. v1.9 drift, round-trip; OTel off-by-default, secret-in-tool-args and secret-in-error never emitted, SDK exporter allowlist).
- `go test ./internal/features/evalloop/` — pass incl. existing 3-case catalog/grade tests, plus trial-layout test, regrade-without-agent test (untouched passes, tampered artifact fails), missing-artifact error test.
- `go run ./cmd/reflect eval loop --smoke` — passed 1/1 (scripted client, credential-free); built binary writes `results.md` with the checkout commit pinned.
- Manual CLI checks: `eval export --transcript`, `eval regrade`, `eval import-seed` → `eval export --session` round-trip.
- `gofmt -l` on touched files — clean.

## Risks / follow-ups

- ATIF is a moving format (v1.4/v1.7/v1.8 drift across mirrors was the report's Risk R1): pin is explicit, validator rejects newer versions instead of misreading them.
- Relay/provider LLM spans are out of scope here by design (Relay-owned); a future Relay facade may enrich LLM spans through the same `Emitter` interface.
- Publishing real per-version model scores requires running the case trials against a configured Relay model and committing the resulting `results.md` numbers with their commit — not done in this change (scripted smoke numbers are not model scores).
