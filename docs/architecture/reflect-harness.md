# Reflect Harness

Reflect treats the agent runtime as a product boundary around provider output.

## Tool-Call Path

1. Relay normalizes provider protocol responses.
2. Reflect validates and resolves tool metadata.
3. Permission, path-safety, and trust policy runs before host execution.
4. Tool execution observes timeouts, cancellation, and path boundaries.
5. Results are redacted, persisted, and returned to the model.
6. Stream retry and reasoning-only recovery handle provider failures.
7. Session cleanup removes dangling tool-use/result turns after cancellation.

## Context Integrity

Compaction preserves API invariants by keeping tool-use and tool-result pairs
valid while clearing or reducing old content according to policy. Token,
turn, cost, and time limits are separate controls and should not be treated as
interchangeable.

## Verification

The harness is testable without live providers through scripted providers and
recorded interactions. Provider protocol and behavioral conformance belongs in
Relay's verification package; Reflect owns host-level UX, permissions, persistence,
and review contracts.

### Running a coding-agent evaluation

Run the credential-free smoke from a source checkout.

```sh
go run ./cmd/reflect eval loop --smoke --artifacts-dir ./.tmp/eval-results
```

The scripted client reads `label.go`, derives an edit from the tool result, writes
the file, and receives the write result through Reflect's session loop. A passing
smoke verifies this path and the grader. Use a configured Relay provider to
measure a model's ability to solve the tasks.

```sh
reflect eval loop --list
reflect eval loop --task all --artifacts-dir ./.tmp/eval-results
reflect eval loop --task page-window,stable-unique --model MODEL
```

Each task starts with a new session and a private working directory. The model
receives the prompt and two tools, `read_file` and `write_file`, scoped to that
directory. After the session ends, the host compiles the submitted Go file and
a trusted driver for `wasip1/wasm`, then runs the module in wazero with no
mounted files, guest environment or network. The driver calls the named
function for each JSON input. The host compares every returned value with the
expected array, which stays outside the agent workspace. Grading requires a
local Go toolchain on PATH (Go 1.22 or newer with WASI support) and a writable
Go build cache. Candidate programs may use the Go standard library.

The JSON summary counts passed, failed, and errored tasks. Wrong answers,
candidate compilation errors and guest traps fail a task. Provider errors and
host setup failures produce a nonzero exit. Each invocation allocates a fresh
run directory. Inside it, `summary.json` links to each trial's transcript,
timestamped events, submitted code, case definition and verdict. Trial records include the model,
provider, agent and grading durations, token count, estimated cost, task digest
and transcript fingerprint. Usage events identify the route Relay selected
when the provider reports it. The files remain after the trial workspace is
removed. The artifact parent defaults to the system temporary directory.
`--timeout` sets the deadline for each trial. An ad hoc `--prompt` produces a
transcript and an ungraded result.

### Choose a model from your own evaluations

Evaluate two models on the same tasks using one configured provider.
These evaluation runs send the benchmark prompts to the provider and can
incur charges. Each run writes a new directory, even if a task fails.

```sh
reflect eval loop --task all --model MODEL_A --artifacts-dir ./runs/a
reflect eval loop --task all --model MODEL_B --artifacts-dir ./runs/b
reflect models compare ./runs/a/*/summary.json ./runs/b/*/summary.json
reflect exec --auto-model ./runs/a/*/summary.json --auto-model ./runs/b/*/summary.json "Fix the failing tests"
```

Use one trusted summary per model. The example assumes each directory
holds one run. For repeated evaluations, use exact paths. The offline
comparison reads the summaries and checks task IDs, hashes, verdict totals,
provider and recorded Reflect revision. It rejects incomplete runs, ungraded
prompts, scripted smoke trials and comparisons with no passing model.
It does not regrade submissions or authenticate the files.

More passes win. Ties go to fewer errors, then lower estimated cost,
shorter total agent time excluding grading, then model ID. Supply
`--prefer-latency` on both commands to prioritize time over cost.
If any trial lacks known pricing or reports estimated tokens, Reflect skips
cost across all models. Use `models compare --json` for a ranked table
without prompts or transcripts.

`exec` explains the choice on stderr and uses it for that run only.
Automatic selection requires a fresh single Relay session. It refuses a
conflicting explicit model, a provider mismatch or a built-in route with
multiple configured deployments. A custom gateway uses its configured
endpoint. Normal model preferences stay in place for later sessions.

### Adding a task

Copy one of the [built-in case files](../../internal/features/evalloop/cases/).
Give the case a unique ID, name the starter file in the prompt, and set
`function` to a Go function with one JSON-decodable argument and one
JSON-encodable result. The arrays `inputs` and `expected` pair by index.
Task source is limited to 64 KiB and each JSON array to 1 MiB. Load and run
your case with `reflect eval loop --task-file ./my-case.json --task my-case`.
Run the same case with another model and compare records with matching
`task_hash` values.

Use `--profile` and repeatable `--patch` flags to evaluate a particular session
configuration. Trials record the model and provider actually mounted. A custom
prompt builder receives the private trial workspace. The grader exposes only
its own file tools permitted by the selected profile. The scripted smoke run
always uses its fixed model, prompt and tool set. [Harness profiles](../user-guide/09-plugins.md#harness-profiles)

The case/verifier split follows Harbor's task format. Keeping the transcript
alongside each verdict follows the trial-inspection workflows in SWE-bench and
mini-SWE-agent. [Harbor](https://github.com/harbor-framework/harbor) ·
[SWE-bench](https://github.com/SWE-bench/SWE-bench) ·
[mini-SWE-agent](https://github.com/SWE-agent/mini-swe-agent)

## Security Rule

Personalized preferences may influence ranking or suggestions, but they cannot
disable objective security, correctness, permission, or audit behavior.
