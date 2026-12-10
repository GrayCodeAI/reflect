# P1-5 — Bounded lint/test fix loop + bootsmoke verify

*Status:* Implemented (bounded loop + bootsmoke extension; targeted tests
pass — see Verification)
*Source:* Report `reports/Top harness features for Reflect.md` P1-5 (lines
329–338), matrix G32+G33; audit
`research_notes/Top harness features for Reflect/reflect_audit.md`. Concepts
only (Aider lint/test loop shape, Devin "prove it boots"); no code copied.
*Existing:*

- `internal/testrunner` already discovers test/typecheck/build/lint checks
  from project markers (Go tests, package-manager scripts incl. `lint`,
  pytest, cargo) and parses runner output. It had **no Go lint check**.
- `internal/engine/validation` has legacy per-file `LintLoop` (extension →
  `go vet {file}` etc., wired in ToolService post-execute) and `TestLoop`
  (only referenced by the integration pipeline, which never actually runs
  tests). Neither uses testrunner discovery, project-level commands, or any
  wall-clock/token budget; both default `Enabled: true` in that legacy path.
- `reflect verify` (`cmd/verify_cmd.go`) already runs testrunner checks.
- **AppVerify already exists** (`internal/tool/app_verify.go` +
  `internal/appverify` recipe/manifest): detect/manifest/smoke actions with
  readiness polling. But its smoke had three defects: it called
  `cmd.Wait()` immediately after polling (a long-lived HTTP server blocks
  Wait until the context timeout, then reports failure), it killed only the
  direct process (`Process.Kill`, orphaning grandchildren holding the port),
  and it had no project-declared server config, no log-line readiness, and
  no evidence artifact with HTTP status/latency/snippet.
- Graceful-exhaustion synthesis exists (`Session.SynthesisForExhaustion`,
  env-gated `REFLECT_GRACEFUL_EXHAUSTION=1`, plain fallback otherwise).

*Decision:* Adopt-host (G32+G33), extend — do not duplicate.

## Decision details

### Bounded loop (`internal/verifyloop`, engine hook)

- **Discovery reuse:** checks come from `testrunner.Detect`, extended with a
  cheap Go lint check (`go vet ./...`, `KindLint`) — deliberately not
  `make lint`/golangci-lint, so `reflect verify` never fails on projects
  lacking that binary. Node `lint`/`typecheck` scripts already discovered.
- **Explicit commands win:** settings `lint_command`/`test_command` (argv
  arrays, no shell) replace discovered checks of that kind.
- **Settings (all opt-in, defaults off):**
  - `auto_lint` (default **false**): run discovered lint+typecheck after edits.
  - `auto_test` (default **false**, separate opt-in): run discovered tests.
  - `auto_lint_test_max_rounds` (default 3, hard ceiling 10),
    `auto_lint_test_max_wall_seconds` (default 300, ceiling 1800),
    `auto_lint_test_max_feedback_tokens` (default 8000, ceiling 32000;
    ~4 chars/token approximation over fed-back failure output).
- **Default decision rationale:** the report says "auto-lint default-on
  cheap *within* the opt-in feature". We read that as: once the user enables
  the feature (`auto_lint: true`), lint runs automatically after edits with
  no per-edit prompting. The setting itself defaults **off** because (a)
  running project-declared commands after every edit is a trust/cost
  decision the user should make once, explicitly; (b) `reflect verify`
  already runs the same checks on demand for everyone; (c) the legacy
  per-file LintLoop already reflects syntax errors by default. Tests stay a
  second, separate opt-in (slower, noisier).
- **Engine integration:** `Session.SetVerifyLoopConfig` (wired from settings
  in `cmd/options.go`, disabled for SSH-workspace sessions). In
  `runTurnLoop`, edit tool batches (Write/Edit/NotebookEdit) mark the
  request dirty; at the model's end-of-turn, one verifyloop round runs.
  Failures are appended to the transcript as a user message and the loop
  continues (the model is the fix callback; Aider shape). A recheck runs on
  the following end-of-turn even if the fix arrived via an untracked tool.
- **Exit-code contract:** pass iff exit 0. Non-zero, timeout, or
  binary-not-found (-1) is fix-needed — never a silent pass.
- **Caps:** rounds, wall-clock (from cycle start), and feedback-token budget
  are checked every round; exceeding any stops the cycle
  (`OutcomeExhausted`) and surfaces a summary — graceful-exhaustion
  synthesis when `REFLECT_GRACEFUL_EXHAUSTION=1`, else the verifyloop plain
  summary. Command argv only, no shell; output bounded (64KiB/check) and
  secret-redacted before feedback.

### Bootsmoke (extend AppVerify, don't duplicate)

Verdict: **AppVerify exists and is the right home** — extended in place
(`internal/tool/app_verify.go`, `internal/appverify`), no new tool.

- **Config:** `.reflect/services.yaml` (`.yml` accepted), already the
  `.reflect/` project-config convention (settings.json, hooks, verify
  manifest all live there). Shape:

  ```yaml
  services:
    - name: api
      command: ["go", "run", "./cmd/api"]        # or a string: "go run ./cmd/api"
      build_command: ["go", "build", "./..."]    # optional, runs before boot
      readiness_url: "http://127.0.0.1:8080/healthz"  # or port: 8080
      readiness_log: "listening on"              # alternative ready signal
      timeout_seconds: 30
  ```

  Commands are fixed argv (string form split on whitespace; no shell).
  At least one readiness signal (URL/port/log line) is expected; with none
  declared the command runs as a one-shot CLI smoke.
- **Source priority:** services.yaml > persisted manifest
  (`.reflect/verify/environment.json`) > detection. `service` input picks a
  named service (unknown name errors, never silently boots another server).
- **Flow:** optional build → start in its own process group → poll
  readiness (HTTP GET / log line / CLI exit) until ready, process exit, or
  timeout → on HTTP success record status + latency + redacted response
  snippet → **always kill the process group** (deferred on every path,
  including failure/timeout; reuses `setCmdProcessGroup`/`killProcessGroup`
  from the tool package) → write redacted evidence artifact to
  `.reflect/verify/artifacts/bootsmoke.json` (status, http_status,
  latency_ms, duration, snippet, log tail) whose path is returned in the
  tool result attached to the turn.
- **Bug fixed en route:** readiness no longer calls blocking `Wait()`;
  exit is monitored on a channel so a healthy long-lived server passes and
  is then killed, instead of hanging to timeout and failing.
- `reflect verify` gains the new Go lint check automatically via testrunner
  discovery. Bootsmoke intentionally stays tool-invoked: starting servers
  is a side-effecting, opt-in act that must not run unconditionally inside
  `reflect verify`.

## Project-settings trust note

`auto_lint`/`auto_test`/caps/`lint_command`/`test_command` are
repository-local, bounded behaviour, so `.reflect/settings.json` project
settings may set them (same class as `repo_map`). Commands are argv-only
(no shell), run only when the user opts in, and are still subject to the
pre-existing tool permission flow for the edits that trigger them. A cloned
repo cannot make checks run on a stock config: both toggles default off.

## Verification

- `go build ./...`
- `go test ./internal/verifyloop/... ./internal/testrunner/... ./internal/appverify/... ./internal/config/ -run 'Verify|Lint|TestLoop|Discover|ParseSummary|Detect'`
- `go test ./internal/tool/ -run AppVerify`
- `go test ./internal/engine/ -run 'VerifyLoop|PostEditVerify'`
- Fixtures: stateful fake lint script (fails first N runs, then passes) for
  fail→fix→pass within cap and cap-exceeded-stops; bootsmoke leak tests
  assert the server port is closed after success **and** after
  readiness-timeout failure (the timeout target is a dead port while the
  real server is killed via its process group).
