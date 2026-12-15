# DeepSeek Harness features in Reflect

The comparison baseline is DeepSeek Harness revision `841f76d3c51966375ebed9b25512ebce4ac02079`. Reflect implements features through its own Go plugin API, CLI, session formats and ACP interface. Upstream includes its own desktop distribution, web client, external services and experimental packages. Its package count measures implementation units. Behavioral coverage is tracked below. [Upstream architecture](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/docs/architecture.md) · [Capability contracts](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/docs/capability-seams.md) · [Workspace inventory](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/pnpm-lock.yaml)

| Capability | Reflect entry point and behavior | Outstanding parity work |
| --- | --- | --- |
| Profiles and application providers | `--profile`, `--patch`, `--preset` and `plugin tree` resolve ordered bindings. The `application` slot selects CLI, headless, ACP/SDK, browser or a host-provided Go application. `reflect web --watch-profile` can reload file-backed configuration for eligible services. | Live replacement of running applications. |
| Services and plugin lifecycle | `harness.Plugin` declares typed model, prompt, tools, shell, loop, journal, title, document renderer, application, command or service implementations. Dependencies start first. Unload runs registered cleanup in reverse order. Child realms have explicit imports. Agent personas can apply a preset that narrows inherited capabilities, supplies a private prompt and selects a child model and turn loop. `/plugins reload ID --cascade` reloads a service and its service consumers in dependency order. A failed startup with successful cleanup attempts to restore the previous graph. | Independent child setup for stateful native model/loop plugins, replacement of in-use host components or leased realm services, and plugin effects across every built-in subsystem. |
| Agent evaluation | `reflect eval loop` runs coding tasks in separate trial workspaces and grades repairs using task checks. `--smoke` verifies grading without inference credentials. | No cross-product model performance comparison is claimed. |
| Headless execution and SDKs | `reflect exec` supports streaming output and session resume. Go, Python and TypeScript SDKs launch Reflect over ACP and support live text, tool approvals, questions, workspace changes, status, cursor-based event reads and waits, and cold resume. All three SDKs offer bounded per-session FIFO queues with deadlines and cancellation, plus cursor-based journal subscriptions that resume after a restart. Headless sessions retain their workspace, work mode and cumulative spend. SSH sessions pin the alias and remote checkout across resumes and forks. | Full upstream request and notification catalogue, including client-specific projections. |
| Session journal and search | Reflect stores structured messages and event journals, supports legacy sessions, JSONL/Zstandard, SQLite and opt-in immutable generations with shared fork history, and indexes saved conversation content for `SessionQuery`. The title provider can derive a name from the journal or the configured model. Session listings expose the title and the original message preview. | Full upstream derived views, automatic cold archival and recovery parity across every backend. |
| Web and desktop | `reflect web` serves embedded browser chat with one-time local pairing, live responses, saved conversations, workspace selection, authenticated approvals, structured questions, session-scoped image uploads and previews, and declarative cards supplied by active packages. The activity panel shows the session team’s durable shared task board, goals, owned background jobs and workflow steps. Users can inspect output from session-owned local terminals, and use the replaceable `document.preview` provider to preview selected text, images, DOCX paragraphs, PPTX slides and XLSX sheets. Users can create, edit and remove durable one-time or recurring reminders. Due items reach the next conversation turn. `--desktop` opens the client in a dedicated supported browser window. | Team account administration, interactive mission control, direct terminal input, Office conversion, workbook recalculation, PDF rendering, signed standalone desktop installers and automatic updates. |
| Tool execution | Reflect has local workspace tools, a replaceable Bash execution provider, shell sandbox choices, an opt-in E2B cloud shell, a WASI program tool with bounded nested calls through the session permission pipeline, PTY tools, an ACP subagent client, replaceable complete tool bundles, and the full DSH behavioral layer: `StrReplaceEditor` (`str_replace_editor`), `FSObservationTracker` (read-before-edit & stale external modification guards), `RepeatToolGuard` (consecutively repeated call reminders), `Present` deliverables + `deliverables.Tracker` per-turn git snapshot diffs (`workspace-changes`), `Timeline` weighted hierarchical task trees, model-invocable `Ralph` bounded fresh-round loops, `SessionList`/`SessionControl`, `Forge` (GitHub/GitLab PR/MR binding & status), `HookBridgeCoordinator` (Claude Code / Codex `hooks.json` bridges), and linked-worktree git sandbox policy (`bwrap`/`seatbelt`). | One swappable filesystem/process backend shared by every tool, PTY and LSP client. Remote PTY, persistent processes, remote LSP, and upstream Windows/macOS GUI frame forwarding (`dsh-shared-texture`) stay out of scope for the Go daemon/CLI. |
| Plugin market | `reflect plugin marketplace generate` creates a deterministic index from local Reflect manifests. The same index supports listing, lookup and package installation. | Upstream registry crawling, multiple release channels, icons, localization and hosted publishing. |
| Integrations | Reflect exposes MCP, installed tools, skills, Claude Code & Codex `hooks.json` bridges, signed GitHub HMAC webhooks (`POST /v1/webhooks/trigger`), `superagent.Engine` (`GET /v1/superagent/attention`) ported from `deepseek-ai/dsh-superagent-prototype` (trigger -> mandate -> ticket -> attention queue), `session.ExportSessionZIP`, `/v1/sessions/{id}/outline` & `/v1/sessions/{id}/export`, `auto_resume` mid-turn recovery detection, `TimeContext`/`TmuxContext`/`@session:` references, `ToolResultPruner` + `OffloadExcessImages` compaction, fail-closed `WriteBehind` checkpoints, `/goal`, `/feedback`, `/sidechat`, and model adapters through Relay. | Upstream third-party IM connectors (Feishu, QQ, WeCom) and Electron desktop updaters. |

Tests exercise the actual SSH helper over stdio, checkout confinement, stale-write rejection and command denial when Linux isolation is unavailable. A live SSH server and successful remote sandbox provisioning still require operator infrastructure. [SSH workspace guide](../user-guide/ssh-workspace.md)

Upstream also provides host-side Office conversion, recalculation and PDF rasterization. Reflect’s built-in Office preview extracts structured content from OOXML files. [Upstream Office capabilities](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/packages/document/office-kit/README.md)

The opt-in E2B provider is Reflect’s cloud-shell implementation. The pinned upstream tree ships SSH, platform sandbox and programmatic tool-calling packages. The E2B adapter has protocol-fixture coverage. Live E2B provisioning requires an account. [Upstream execution packages](https://github.com/deepseek-ai/deepseek-harness/tree/841f76d3c51966375ebed9b25512ebce4ac02079/packages/ssh)

The checkouts for Relay, GrayCode Platform, and GrayCode Logo retain their own build and release workflows. The native port lives in the Reflect module. [Plugin guide](../user-guide/09-plugins.md) · [SDKs](../../sdk/README.md) · [WebAssembly program tools](../user-guide/42-programs.md) · [Evaluation harness](./reflect-harness.md)

## Run the harness locally

From the Reflect checkout, run the SDK contracts against the real ACP server,
then run the offline coding evaluation. Trial artifacts include the grader
results.

```sh
make test-sdk
go run ./cmd/reflect eval loop --smoke --artifacts-dir ./.tmp/eval-results
go run ./cmd/reflect --profile offline web --open
```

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
