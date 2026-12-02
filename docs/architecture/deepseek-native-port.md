# DeepSeek Harness features in Reflect

The comparison baseline is DeepSeek Harness revision `841f76d3c51966375ebed9b25512ebce4ac02079`. Reflect implements features through its own Go plugin API, CLI, session formats and ACP interface. Upstream includes its own desktop distribution, web client, external services and experimental packages. Its package count measures implementation units. Behavioral coverage is tracked below. [Upstream architecture](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/docs/architecture.md) · [Capability contracts](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/docs/capability-seams.md) · [Workspace inventory](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/pnpm-lock.yaml)

| Capability | Reflect entry point and behavior | Outstanding parity work |
| --- | --- | --- |
| Profiles and application providers | `--profile`, `--patch`, `--preset` and `plugin tree` resolve ordered bindings. The `application` slot selects CLI, headless, ACP/SDK, browser or a host-provided Go application. `reflect web --watch-profile` can reload file-backed configuration for eligible services. | Live replacement of running applications. |
| Services and plugin lifecycle | `harness.Plugin` declares typed model, prompt, tools, loop, journal, title, application, command or service implementations. Dependencies start first. Unload runs registered cleanup in reverse order. Child realms have explicit imports. Agent personas can apply a preset that narrows inherited capabilities, supplies a private prompt and selects a child model and turn loop. `/plugins reload ID` replaces an eligible service. | Independent child setup for stateful native model/loop plugins, reload across active consumers and a full equivalent of upstream plugin effects across every built-in subsystem. |
| Agent evaluation | `reflect eval loop` runs coding tasks in separate trial workspaces and grades repairs using task checks. `--smoke` verifies grading without inference credentials. | No cross-product model performance comparison is claimed. |
| Headless execution and SDKs | `reflect exec` supports streaming output and session resume. Go, Python and TypeScript SDKs launch Reflect over ACP and support live text, tool approvals, questions, workspace changes, status, cursor-based event reads and waits, and cold resume. All three SDKs offer bounded per-session FIFO queues with deadlines and cancellation, plus cursor-based journal subscriptions that resume after a restart. | Full upstream request and notification catalogue, including client-specific projections. |
| Session journal and search | Reflect stores structured messages and event journals, supports legacy sessions, JSONL/Zstandard, SQLite and opt-in immutable generations with shared fork history, and indexes saved conversation content for `SessionQuery`. The title provider can derive a name from the journal or the configured model. Session listings expose the title and the original message preview. | Full upstream derived views, automatic cold archival and recovery parity across every backend. |
| Web and desktop | `reflect web` serves embedded browser chat with one-time local pairing, live responses, saved conversations, workspace selection, authenticated approvals, structured questions, session-scoped image uploads and previews, and declarative cards supplied by active packages. The activity panel shows goals, owned background jobs and workflow runs with their recorded step outcomes. Users can create, edit and remove durable one-time or recurring reminders. Due items reach the next conversation turn. `--desktop` opens the client in a dedicated supported browser window. | Team management and interactive mission workflow control, an interactive terminal panel, Office document previews and account management. Signed standalone desktop installers and automatic updates. |
| Tool execution | Reflect has local workspace tools, a replaceable Bash execution provider, shell sandbox choices, an opt-in E2B cloud shell, a WASI program tool with bounded nested calls through the session permission pipeline, PTY tools, an ACP subagent client and replaceable complete tool bundles. | One swappable filesystem/process backend shared by every tool, PTY and LSP client. Live E2B verification, a common remote filesystem/process provider such as the upstream SSH backend, and TypeScript program authoring with parallel subcalls. |
| Integrations | Reflect exposes MCP, installed tools, skills, hooks and model adapters through Relay. | Upstream account flows, its full connector catalogue and experimental services require separate implementation and verification. |

The opt-in E2B provider is Reflect’s cloud-shell implementation. The pinned upstream tree ships SSH, platform sandbox and programmatic tool-calling packages. The E2B adapter has protocol-fixture coverage. Live E2B provisioning requires an account. [Upstream execution packages](https://github.com/deepseek-ai/deepseek-harness/tree/841f76d3c51966375ebed9b25512ebce4ac02079/packages/ssh)

The checkouts for Relay, GrayCode Platform, and GrayCode Logo retain their own build and release workflows. The native port lives in the Reflect module. [Plugin guide](../user-guide/09-plugins.md) · [SDKs](../../sdk/README.md) · [WebAssembly program tools](../user-guide/42-programs.md) · [Evaluation harness](./reflect-harness.md)

## Check the session backends

The default backend is JSONL. With `REFLECT_SESSION_BACKEND=sqlite`, sessions use the SQLite database in the session directory and can import existing file-backed conversations. With `REFLECT_SESSION_BACKEND=generations`, an explicit migration publishes a verified generation while preserving its source. Reads select the newest canonical generation and report corrupt or unsupported data.

```sh
REFLECT_SESSION_BACKEND=sqlite reflect sessions migrate "$id" --json
REFLECT_SESSION_BACKEND=generations reflect sessions migrate "$id" --json
```

## Upstream inventory covered by the comparison

The pinned workspace lockfile declares 419 packages and six apps. The apps cover the CLI, the web app, the desktop client, its host, its publisher and the plugin-market generator. The table groups every package directory counted in that revision. The counts describe the audit scope. The capability table above records the behaviors verified in Reflect. [Pinned workspace lockfile](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/pnpm-lock.yaml)

| Area | Packages | Upstream directories under `packages/` |
| --- | ---: | --- |
| Runtime and configuration | 43 | `boot`, `bundle`, `core`, `extensions`, `host`, `preset`, `settings` |
| Applications and rendering | 81 | `client`, `shared-texture` |
| Protocol and integration | 26 | `acp`, `api`, `connector`, `mcp`, `sdk` |
| Identity and inference | 16 | `account`, `credentials`, `identity`, `llm`, `telemetry` |
| Session, workspace and state | 50 | `compaction`, `context`, `feedback`, `goal`, `session`, `session-query`, `storage`, `workspace` |
| Tools and automation | 56 | `attachment`, `browser-use`, `computer-use`, `deliverables`, `document`, `guard`, `interaction`, `jobs`, `lsp`, `plan`, `ptc-runtime`, `schedule`, `skill`, `spill`, `subagent`, `team`, `todo`, `web`, `workflow` |
| Files and processes | 32 | `fs`, `sandbox`, `shell`, `ssh`, `subprocess`, `terminal` |
| Build and shared libraries | 36 | `test-support`, `typert`, `util` |
| Experimental packages | 79 | `experimental` |
