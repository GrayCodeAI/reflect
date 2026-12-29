<h1 align="center">AI Coding Agent for Your Terminal</h1>

<p align="center">
  AI coding agent for your terminal — built for <strong>developers</strong>, not teams or enterprises (yet).
</p>

<p align="center">
  <a href="https://golang.org/"><img src="https://img.shields.io/badge/Go-1.27.2+-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue?style=flat-square" alt="License"></a>
  <a href="https://github.com/GrayCodeAI/reflect/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/GrayCodeAI/reflect/ci.yml?style=flat-square&label=tests" alt="CI"></a>
  <a href="https://github.com/GrayCodeAI/reflect/releases"><img src="https://img.shields.io/github/v/release/GrayCodeAI/reflect?style=flat-square&label=release&color=green" alt="Release"></a>
  <a href="https://pkg.go.dev/github.com/GrayCodeAI/reflect"><img src="https://img.shields.io/badge/godoc-reference-00ADD8?style=flat-square&logo=go" alt="GoDoc"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick Start</a> ·
  <a href="#features">Features</a> ·
  <a href="#usage">Usage</a> ·
  <a href="#skills">Skills</a> ·
  <a href="#tools">Tools</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#performance--benchmarks">Benchmarks</a> ·
  <a href="#contributing">Contributing</a>
</p>

---

## Why reflect

reflect is an AI-powered coding agent that lives in your terminal. It reads your codebase, writes and edits files, runs tests, and manages git — all through natural language. Unlike IDE-bound tools, reflect works over SSH and on any machine with a shell.

Reflect is an independent open-source GrayCodeAI project that works in any
repository. It integrates with other applications through its CLI, JSON and JSONL
automation output, ACP, and MCP server. [Relay](https://github.com/GrayCodeAI/relay-go)
is a separate, independently released model runtime used through its public API.

**Developer path:** one machine, keychain credentials, local memory. Run `reflect path` to check readiness.

- **Model-agnostic** — 29 provider gateways through [relay](https://github.com/GrayCodeAI/relay-go) (see `reflect --help`), including Anthropic, OpenAI, Gemini, Fireworks AI, DeepSeek, and Ollama — no vendor lock-in, no subscription required
- **Zero CGO** — single static binary, cross-compiled for linux/darwin/windows on amd64/arm64; no Python, no Node, no Docker required
- **Privacy-first** — your code never leaves your machine except to the LLM API you choose; credentials in the OS keychain, never in `.env`
- **Runs anywhere** — host execution on any machine with a shell, including over SSH; works on the box the code lives on
- **Permission-gated** — approval gates, permission tiers, sandboxes (`auto|os|docker|microsandbox`) and Plan/Build/Review modes by default, not bolted on
- **Extensible** — 40+ built-in tools, MCP server support, community skill registry

The closest structural rivals are the vendor-locked CLIs (Claude Code, Codex,
Gemini CLI) and the Python gateways (LiteLLM). Reflect's bet is the opposite
shape: Go-native, model-agnostic, and safe-by-default on any shell.

## Status

**Reflect 0.0.1 is released.** Prebuilt archives are on the
[releases page](https://github.com/GrayCodeAI/reflect/releases), and the install
script, Homebrew tap, Nix flake, and Go toolchain commands below fetch, verify,
and install them. Version numbering restarted at 0.0.1, which
follows 1.3.1. If you have a 1.x version, reinstall to move: the update check
does not offer 0.0.1. Until 1.0, a release may change the CLI, JSON/JSONL and
integration contracts; the changelog lists every breaking change.

Follow [GrayCode](https://github.com/GrayCodeAI) for progress and release notes
at [graycodeai.com](https://graycodeai.com/changelog).

## Install

Install v0.0.1 on linux, macOS or Windows (amd64/arm64; on Windows run `install.sh` from Git Bash, MSYS2 or Cygwin):

```bash
# Script: installs ~/.reflect/bin/reflect-<version> and links it as ~/.reflect/bin/reflect.
# Always checks the archive's SHA-256 against checksums.txt; also verifies the
# cosign signature of checksums.txt when cosign is installed (it says so when
# it is not). Set REFLECT_REQUIRE_COSIGN=1 to refuse installing without cosign.
curl -fsSL https://raw.githubusercontent.com/GrayCodeAI/reflect/v0.0.1/install.sh | sh

# Pin a version or choose the install prefix (see: sh install.sh --help)
curl -fsSL https://raw.githubusercontent.com/GrayCodeAI/reflect/v0.0.1/install.sh | sh -s -- --version 0.0.1 --prefix "$HOME/.reflect"

# Homebrew (macOS & Linux via GrayCodeAI/homebrew-tap)
brew install GrayCodeAI/tap/reflect

# Nix flake (Linux & macOS)
nix run github:GrayCodeAI/reflect

# Go toolchain (Go 1.27.2+): build the tagged module from source
go install github.com/GrayCodeAI/reflect/cmd/reflect@v0.0.1
```

Each release carries `reflect_<version>_<os>_<arch>` archives for
linux/darwin/windows on amd64/arm64, `checksums.txt`, its cosign signature
bundle `checksums.txt.sigstore.json`, and SPDX SBOMs; the release notes show how
to verify them by hand. npm platform wrapper packages live under `npm/` (validated by
`scripts/validate-npm.sh`; published by the gated `npm` job in
`.github/workflows/release.yml` once the `@graycodeai` org enables trusted
publishing) and ACP IDE extensions for VS Code, Zed, and JetBrains live
under `editors/` (VS Code publish gated on `VSCE_PAT`; see `editors/README.md`).

If `~/.reflect/bin` is not on your `PATH`, add it to your shell profile.

Then:

```bash
reflect            # interactive REPL (/config on first run: API key + model)
reflect path       # verify readiness
```

## Quick Start (contributors — from source)

This development revision uses `REFLECT_*` environment variables, `.reflect`
state paths, and the `reflect` keychain namespace. Configure credentials and
migrate any existing settings to these names before using the new binary.

```bash
git clone https://github.com/GrayCodeAI/reflect && cd reflect
go build -o reflect ./cmd/reflect
./reflect

# First run — paste API key in /config (stored in macOS Keychain / Linux keyring)
# Verify readiness
./reflect path
```

**No Docker or container runtime is required.** Reflect executes agent commands
directly on the host. Run `reflect path` (or `reflect doctor`) to see an onboarding
checklist: credentials → model → catalog → ecosystem.

See [docs/SECURITY-DEVELOPER.md](docs/SECURITY-DEVELOPER.md) for the credential model.
Do not put API keys in shell env or `.env` for reflect.

### Build from a request

Build the sibling CLIs once, then run the workflow against a clean Git repository:

```bash
(cd ../resolve && go build -o resolve ./cmd/resolve)
(cd ../record && go build -o record ./cmd/record)
(cd ../recall && go build -o recall ./cmd/recall)
(cd ../rally && go build -o rally ./cmd/rally)
(cd ../rivet && go build -o rivet ./cmd/rivet)
./reflect work --request 'Build the requested feature' --repo /path/to/project \
  --resolve-bin ../resolve/resolve --record-bin ../record/record \
  --recall-bin ../recall/recall --rally-bin ../rally/rally \
  --rivet-bin ../rivet/rivet --verify 'go test ./...'
```

`reflect work` creates a Resolve work item automatically, reads Recall context,
creates a branch and worktree, and asks Reflect to implement the request through
Relay. It verifies the resulting commit, creates a Record checkpoint, stores
a sourced Recall outcome, and posts Rally updates. The item moves to
`in_review`; the output prints the worktree, checkpoint, and memory IDs. You
can also pass an existing Resolve ID instead of `--request`. Failed runs keep
the worktree for inspection. Add `--pr` to push the verified branch to `origin` and
open a draft GitHub PR through `gh`; without it, the work stays local.
With `--rivet-bin`, verification keeps a full raw log outside the worktree and
shows a compact result. Use `--verify-block NAME` instead of `--verify` to
verify and run a Rivet block already committed in the target repository.

The default `--auto semi` allows file edits but denies unattended shell tool
calls. Use `--auto full` when the agent needs shell tools and you trust the
ticket and repository. See [docs/WORKFLOW.md](docs/WORKFLOW.md) for the full
local workflow and its current limits.

Optional: install the current `main` with the Go toolchain. `@latest`
resolves to the newest Reflect release (v0.0.1 today); pin an explicit version
for reproducible installs.
```bash
go install github.com/GrayCodeAI/reflect/cmd/reflect@main
```

## Features

### Interactive Terminal UI

Built with [Bubble Tea](https://github.com/charmbracelet/bubbletea) for a smooth, keyboard-driven experience with vim-style keybindings.

### 40+ Built-in Tools

| Category | Tools |
|---|---|
| **Files** | `Read`, `Write`, `Edit`, `LS`, `Glob`, `Grep` |
| **Shell** | `Bash`, `PowerShell`, `CronCreate`, `CronDelete` |
| **Git** | `GitCommit`, `SmartCommit`, `EnterWorktree`, `ExitWorktree` |
| **Web** | `WebFetch`, `WebSearch`, `CodeSearch` |
| **Tasks** | `TodoWrite`, `TaskCreate`, `TaskList`, `TaskUpdate` |
| **Code** | `LSP` diagnostics, `CodeSearch`, `NotebookEdit`, `SQL` (read-only DB exploration) |
| **MCP** | `ListMcpResources`, `ReadMcpResource` |

### Portable Execution Graph

Export the latest or a selected Reflect session as validated graph nodes, edges,
and lifecycle events:

```bash
reflect graph export
reflect graph export <session-id>
reflect graph export --mission-dir /path/to/mission

# Explicitly privacy-normalize and sync the graph for a connected cloud project
reflect cloud graph sync <session-id>
reflect cloud graph sync --mission-dir /path/to/mission
```

Syncing needs a [GrayCode Cloud](#graycode-cloud-optional) connection.

The export contains metadata and hashes, not prompts, tool arguments/results,
policy reasons, verification evidence, or runtime output. Persisted chat
sessions automatically append privacy-safe permission, enabled approval-gate,
and `VerifyPlanExecution` summaries for subsequent graph exports. Mission runs
also persist a portable `mission-graph.json`; the mission form is validated and
synchronized explicitly with the `--mission-dir` variants above.

### GrayCode Cloud (optional)

GrayCode Cloud is the optional, opt-in hosted control plane for device login,
usage, delivery context and graph sync. Reflect works fully without it and sends
nothing until you connect. It is alpha and still being rolled out: if
`reflect cloud login` cannot reach `cloud.graycodeai.com`, the hosted service is
not available to you yet, and nothing else in Reflect is affected.

```bash
reflect cloud login                     # browser device login
reflect cloud status                    # endpoint, device, project, token storage
reflect cloud context                   # sync repository, branch, CI and deployment context
reflect cloud graph sync <session-id>   # upload a privacy-normalized execution graph
```

- **Endpoint.** New connections use `https://cloud.graycodeai.com` unless you
  pass `--endpoint` or set `REFLECT_CLOUD_URL` (for example a local Worker at
  `http://127.0.0.1:8787`). Only `https://` is accepted, except plain
  `http://` on `localhost`, `127.0.0.1` and `[::1]`. A saved connection keeps
  the endpoint that issued its token. `https://api.graycodeai.com` is the
  browser API and rejects device tokens.
- **What is sent.** Once connected, each `reflect exec` run reports one usage
  event (model, token counts, duration, status). This is fail-open: it never
  changes the run's result, and reflect waits at most 3 seconds for it after the
  output is written. `reflect cloud context` and `reflect cloud graph sync` are
  explicit, and any rejection is reported as an error.
- **Device token.** reflect keeps the token in the macOS Keychain or the Windows
  Credential Manager. Linux and other platforms have no credential-store
  integration yet, so the token is written to `.tokens` in the Reflect config
  directory (`~/.config/reflect/.tokens` by default, or `$REFLECT_CONFIG_DIR/.tokens`)
  as plaintext with mode `0600`. `reflect cloud login`/`connect` print a warning
  when that happens and `reflect cloud status` shows where the token lives.
- **Manual connection.**
  `reflect cloud connect --device-id <id> --project-id <id> --token-stdin < token.txt`
  saves an existing device; without `--token-stdin` it prompts for the token
  without echo. `--token <value>` still works but is
  deprecated because it exposes the token in shell history and `ps`.

### Multi-Agent Mission Mode (optional)

For larger tasks, decompose work into parallel feature branches (power-user / future team workflows):

```bash
reflect mission "Add auth, rate limiting, and logging"
```

Each sub-agent runs in its own git worktree with full autonomy.

### Community Skills

Install modular instruction packages for specialized workflows:

```bash
reflect skills install owner/repo   # install from a public GitHub repository
reflect skills list                 # list installed skills
reflect skills audit                # security scan installed skills
```

`reflect skills search` and `reflect skills trending` read the published
`registry-latest` index from
[GrayCodeAI/graycode-skills](https://github.com/GrayCodeAI/graycode-skills/releases/tag/registry-latest)
(override with `REFLECT_SKILLS_INDEX`).

### Plan, Build, Review

The CLI uses its original full-width chat layout, with the input fixed at the
bottom and model, permissions, workspace, and usage in the footer.

- **Plan** researches the task with read-only tools and produces one Markdown plan.
  Reflect saves the completed answer in project- and conversation-scoped user
  state, outside the source tree. `/plan show` reopens it.
- **Build** implements changes under the selected permission policy.
- **Review** inspects code and reports findings without modifying project files.

Press **Shift+Tab** to cycle Plan → Build → Review, or **F2** to choose a mode.
Use `/plan <task>` to begin planning and `/mode build` to switch to implementation.
F3 opens permissions.
Use `/status`, `/cost`, and `/keybindings` for details when you need them.

Work modes, permission tiers, and folder trust remain independent. A mode switch
never grants additional permissions. `/permission` manages tiers, rules, trust,
and dry-run; `/autonomy` remains available for tier settings. Loading a local
skill reads its instructions; subsequent tool calls follow their own permissions.

For complex work, `/spec` opens an optional advanced workflow with discovery
interviews (`AskUserQuestion` + `SpecInterview` + CAPA clarification memory),
isolated loopback interactive HTML mockups (`SpecMockup` with `baseline` and
pixel/structural `diff`, `/spec mockup verify`, `/spec mockup open`, and
`reflect cloud mockup publish`), proposal/spec/design/plan/tasks phases, explicit
implementation approval, fresh-context slice execution (`/spec run [--verify "<cmd>"] [--max N] [--parallel] [--sandbox auto|os|docker|microsandbox]` /
`reflect spec run`), and safe archive+rollback restarts (`/spec restart --stash`).
It gates implementation at every permission tier, including Autonomous.
`/spec status` reports progress; `/spec phases` lists `tasks.md` slices;
`/spec reset` leaves the workflow. Ordinary Plan mode does not start it or
create its document set.

When splitting cleanly separable implementation work across parallel branches,
use `/children`, `/children compare`, `/children diff <id>`,
`/children merge <id> [merge|squash|ff]`, and `/children drop <id> [--force]`
(also exposed via `reflect web` and daemon HTTP APIs), with optional OS or
hardened container/microVM sandbox isolation (`sandbox="auto|os|docker|microsandbox"`)
and automatic `.reflect/worktree-setup.sh` hooks. For coordinated multi-repo
changes, use `reflect workspace init|status|branch` (and `/workspace`). For
pinned Cosign-verified skills, use `reflect skills install <name>@<version>`
(`REFLECT_REQUIRE_SKILL_COSIGN=1` to require Cosign) and `reflect skills verify`.
For cloud-synced mission tracking and adaptive Relay routing, use
`reflect cloud mission heartbeat|attention|poll` and `REFLECT_ADAPTIVE_ROUTING=1`.

### MCP & LSP Support

Connect external tools via [Model Context Protocol](https://modelcontextprotocol.io/) and get code intelligence through Language Server Protocol. MCP also supports a WebSocket transport (opt-in) in addition to stdio/HTTP.

### Watch Mode (AI-comment loop)

`reflect --watch` watches your tree for `AI!` (do it now) and `AI?` (answer my question) comments and acts on them automatically — leave a directive in code, save, and reflect responds. Off by default; enabled via the `--watch` flag.

### CI / GitHub Action

A bundled GitHub Action (`.github/actions/reflect`) runs reflect in your pipeline: interactive mode on `@reflect` mentions in issue/PR comments, automation mode on labeled issues/PRs, and skill dispatch when a prompt begins with `/` (e.g. `/code-review`).

### Messaging Gateways (opt-in)

The daemon exposes Telegram, Discord, and Slack gateways so you can chat with reflect from your messaging app. Disabled by default; enabled per-channel via daemon config.

### AST Repo-Map & Codebase Analysis

An AST-based repository map (`internal/context/repomap`) gives the model a structural overview of your code. On first run, reflect can auto-analyze the codebase to seed context (default-off, opt-in).

### Auto-Lint / Auto-Fix Cycle

After edits, reflect can run the matching linter and iterate on fixes (bounded retries) before handing back. Opt-in; preserves existing behavior when disabled.

### Image / Multimodal Context

Feed screenshots and images into the conversation for vision-capable models (`internal/engine/vision.go`).

### Plan & Explore Sub-Agents

Read-only sub-agent modes: `plan` decomposes a task into steps, `explore` investigates the codebase with a configurable thoroughness budget (`quick` / `medium` / `very-thorough`).

### Conventional-Commit Generation

`SmartCommit` and the diff summarizer generate Conventional Commit messages from your staged changes.

### Durable Workflows & Approval Gates

LangGraph-style durable workflows with named, resumable step checkpoints and optional human-in-the-loop approval gates that persist the gate decision.

### Structured Output

Request JSON-Schema-constrained responses; results are validated against the schema and retried once on mismatch.

### YAML Agents & Tasks

Define personas and eval tasks in YAML (in addition to markdown personas), including per-agent display `color` and lifecycle `hooks`.

### IT-Managed Policy Tier

An optional, non-excludable org-policy rule tier (highest precedence) with HTML-comment stripping of rule files for IT-managed deployments.

### Adopted Capabilities (env-gated)

Features adopted from open-source agent projects. Most are off by default unless explicitly enabled (rows note their exceptions); see each section for details.

| Feature | Flag / Command | What it does |
|---|---|---|
| Best-of-N fan-out | `reflect exec --fanout N` | Run the same prompt in N isolated worktrees, compare, merge winner |
| Completion notifications | `REFLECT_NOTIFY_WEBHOOK_URL` / `REFLECT_NOTIFY_TELEGRAM_TOKEN` + `_CHAT_ID` | Webhook or Telegram ping when a run finishes |
| Incremental system-context | `REFLECT_INCREMENTAL_CONTEXT=1` | Reconcile dynamic sections instead of rebuilding the prompt |
| Tool-catalog shrink | `REFLECT_TOOL_SHRINK=1` | Compress the tool catalog sent on every request |
| Compaction segments | `REFLECT_COMPACTION_SEGMENT_DETAIL=verbose\|balanced\|minimal\|none` | Persist verbatim compacted turns to disk |
| Skill curator | `reflect skills curator status/run/pin/unpin/archive` (usage recording on by default; `REFLECT_SKILL_CURATOR=0\|false\|no\|off` disables) | Auto-archive cold agent-created skills (recoverable) |
| Structural code match | `CodeMatch` tool | Tree-sitter-style query search. cgo builds: Go/Python/TS/TSX grammars. Release builds (`CGO_ENABLED=0`): **Go files only** via a pure-Go `go/ast` subset (function/method/type/call patterns); python/typescript/tsx return a requires-cgo error — see `reflect doctor` and `docs/plans/top20-followup-codematch-go.md` |
| Composable toolsets | `reflect toolset [name]` + `Toolset` tool | Named tool groups (research, dev, ops, full_stack) |
| App verification | `AppVerify` tool | Boot-smoke check with readiness polling and evidence artifacts |
| Media generation | `GenerateMedia` tool | Image-only generation with local persistence. The Relay facade wiring is compiled into release builds and env-gated: set `REFLECT_MEDIA=1` plus `REFLECT_MEDIA_API_KEY` / `REFLECT_MEDIA_BASE_URL` / `REFLECT_MEDIA_MODEL`; hidden from the default tool catalog while unwired — see `reflect doctor`. Backend seam: `tool.SetMediaEngine` |
| Voice transcription | Telegram voice notes + `stt` package | Transcribe Telegram voice/audio into the prompt. Env-gated Relay wiring compiled into release builds: `REFLECT_STT=1` plus `REFLECT_STT_API_KEY` / `REFLECT_STT_BASE_URL` / `REFLECT_STT_MODEL` (seam: `stt.SetTranscriber`). The TUI `/voice` command instead needs external `whisper` plus `sox` or `ffmpeg` binaries (see `reflect doctor`) |
| Bounded autonomous budgets | `internal/engine` (`AutonomousBudget`) | Track turns/tokens/time/continuations; report why a run stopped (budget vs gate-passed vs error) |
| Agent family messaging | `internal/multiagent` (`FamilyMessenger`) | Direct parent/sibling/child messages with pending caps + rate limits |
| Path reservations | `internal/multiagent` ledger | Detect overlapping-file changes between parallel branches |
| Live agent status | `GET /v1/agent/status` (daemon) | Machine-readable working/idle/stale per session |
| X/Twitter search | `SearchX` tool | Live X search by forwarding a query to an xAI endpoint with server-side search; returns a cited summary. Requires `XAI_API_KEY` (or `GROK_API_KEY`) |
| Token-cheaper file views | `Read` tool `--minify` | Read-only, comment-stripped, whitespace-dense file view (Go via `go/parser`; other languages string-aware; never touches disk) — fewer tokens per read |
| Classified provider hints | `internal/errhint` | Buckets provider errors (Auth/RateLimit/Connectivity/ModelNotFound/ContextOverflow) into a one-line fixable next step. Wired into TUI error rows (`friendlyErrorMessage`) and `reflect exec` CLI errors |
| Atomic install transactions | `internal/installtxn` | Cross-process staged install/remove with rollback. Wired into skill install (atomic `SKILL.md` publish) |
| Test command discovery | `internal/testrunner` | Auto-detect test/verify commands (Go/npm/bun/pnpm/yarn/pytest/cargo) and parse runner output into structured results. Wired into `reflect verify` |
| Circuit breaker | `internal/circuitbreaker` | Closed/open/half-open retry-storm protection with cooldown. Wired into auto-compaction (cooldown + half-open auto-retry) |
| Smart turn routing | `internal/smartrouting` | Deterministic simple/strong turn classifier with fail-toward-strong safety. Wired into per-turn model selection (`settings.smart_routing`) |
| Conversation arc | `internal/conversationarc` | Durable sidecar memory of goals/decisions/milestones/phase with a byte-stable summary. Wired into sessions (loaded on open, saved on close, injected into the system prompt) |
| Relevance pruning | `internal/relevanceprune` | Token-budgeted context pruning preserving recent turns/tool calls/errors. Wired into compaction as a `relevance` strategy |
| Tool-result clearing | `internal/engine` (`ClearOldToolResults`) | Two-tier context management: at 80% of the context window, stale tool-result content is replaced with `[output cleared]` placeholders (tool_use kept intact) before compacting — a gentler tier below compaction |
| Approval pause timing | `internal/permissions` | Approval requests record decision timestamp + human deliberation duration (`DecisionAt`/`PauseDuration`) for approval-latency observability |
| Graceful exhaustion | `internal/engine` (`SynthesisForExhaustion`) | When turn/token/time limits hit, one final tools-disabled LLM call synthesizes a coherent completion (accomplished/remaining/next steps) instead of a bare stop line. Opt-in via `REFLECT_GRACEFUL_EXHAUSTION=1` |
| Deterministic replay cache | `internal/replaycache` (`REFLECT_REPLAY_CACHE_DIR`) | Disk-persisted SHA-256-keyed cache of completions; identical requests replay stored responses for reproducible regression runs |

## Usage

### Interactive Mode

```bash
reflect                              # Start REPL
reflect -r abc123                    # Resume session
reflect -c                           # Continue latest session
reflect --provider openai --model gpt-4o  # Override provider
```

### Permission Examples

```bash
# Inside the TUI
/autonomy
/autonomy tier builder
/autonomy allow Bash(git:*)
/autonomy deny Bash(rm -rf *)
/autonomy save project

/spec add dark mode support
```

### Non-Interactive Mode

```bash
reflect -p "explain this repo"                    # Print response, exit
reflect -p "fix tests" --allowed-tools "Bash(go test:*) Edit Read"
reflect exec "refactor auth module"               # Full engine, non-interactive
reflect exec --auto full "add error handling"     # Full autonomy
reflect exec --worktree "add rate limiting"       # Isolated branch
reflect exec --agent reviewer "review last commit" # Custom persona
```

### Diagnostics & ecosystem

```bash
reflect path                   # Developer path readiness (setup + security)
reflect doctor                  # Full health report (relay + token pipeline panel)
reflect ecosystem               # Ecosystem panel only
reflect preflight               # Quick ready-to-chat check
make path                    # Developer path verification
make smoke                   # Build + quick verification script
```

See [docs/SECURITY-DEVELOPER.md](docs/SECURITY-DEVELOPER.md).

See [docs/ecosystem-message-flow.md](docs/ecosystem-message-flow.md) for how relay connects during a chat session, and [docs/ECOSYSTEM-WIRING.md](docs/ECOSYSTEM-WIRING.md) for the current-to-proposed architecture and repository boundaries.

In the TUI: `/path`, `/ecosystem`, `/memory` (AGENTS.md).

### Daemon Mode

```bash
reflect daemon start              # Background HTTP server on port 4590
reflect daemon status             # Check if running
reflect daemon stop               # Graceful shutdown
```

Endpoints: `GET /v1/health`, `GET /v1/ready` (dependency-aware readiness), `POST /v1/chat` (JSON or SSE streaming)

### Browser and desktop chat

```bash
reflect web --open                 # Open and pair the default browser
reflect web --desktop              # Open a dedicated Chrome, Chromium or Edge window
reflect --profile offline web      # Use the offline harness profile
```

The browser server listens on loopback and selects an available port. To open it
manually, visit the printed address and paste the key from the printed key file.
Both the key and the automatic pairing link are scoped to this running server.
The desktop window uses a temporary browser profile.

Pick a conversation from **Session history** to continue it, or use **New session**
and expand **Session settings** to specify a workspace directory, model or agent.
With a vision-capable model, **Attach images** adds PNG, JPEG, WebP or GIF files
to the turn. By default a turn accepts four images, up to 10 MiB and 16 million
pixels each, and 20 MiB combined. Saved conversations include authenticated
image previews and preserve the images when you continue the session.
Choose **Preview file** to inspect a local document without adding it to the
conversation. It displays text, Markdown, raster images, Word paragraphs,
PowerPoint slide text and spreadsheet cells. **Session activity** shows tasks
and workflows. **Terminal output** shows the current session’s local PTY output.
The browser streams responses and tool status. When Reflect requests permission,
the browser shows the operation and offers **Deny** or **Allow once**. It also
displays the choices from a tool's question. **Stop** cancels the current
generation and its pending requests. Close the desktop window or press Ctrl+C
in the terminal to stop the server.

### Mission Mode

```bash
reflect mission "Add auth, rate limiting, and logging"
reflect mission --workers 6 "Refactor into microservices"
reflect mission --dry-run "What would this decompose into?"
reflect mission --from-tasks                 # Execute validated dependency waves
```

## Providers

reflect works with any LLM provider. **Developer path:** paste keys in `/config` (stored in OS keychain) — not shell env or `.env`. Use `reflect credentials status` to verify.

| Provider | ID | Key (via `/config`) |
|---|---|---|
| Anthropic | `anthropic` | `ANTHROPIC_API_KEY` |
| OpenAI | `openai` | `OPENAI_API_KEY` |
| Google Gemini | `gemini` | `GEMINI_API_KEY` |
| OpenRouter | `openrouter` | `OPENROUTER_API_KEY` |
| Fireworks AI | `fireworks` | `FIREWORKS_API_KEY` |
| xAI (Grok) | `grok` | `XAI_API_KEY` |
| Z.AI | `z-ai` | `ZAI_API_KEY` |
| CanopyWave | `canopywave` | `CANOPYWAVE_API_KEY` |
| OpenCode Go | `opencodego` | `OPENCODEGO_API_KEY` |
| Kimi (Moonshot) | `kimi` | `MOONSHOT_API_KEY` |
| Xiaomi (MiMo) Pay-as-you-go | `xiaomi_mimo_payg` | `XIAOMI_MIMO_PAYG_API_KEY` |
| Xiaomi (MiMo) Token Plan | `xiaomi_mimo_token_plan` | `XIAOMI_MIMO_TOKEN_PLAN_API_KEY` (pick region in `/config`) |
| Ollama (local) | `ollama` | `OLLAMA_BASE_URL` (no API key) |

Provider routing, model resolution, and retries are handled by [relay](https://github.com/GrayCodeAI/relay-go).
For deployment-aware routing, set `"deployment_routing": true` in `~/.reflect/settings.json`
(global settings; there is no `REFLECT_DEPLOYMENT_ROUTING` environment variable, and the
project `.reflect/settings.json` copy is stripped on load). Reflect will route canonical model IDs through
Relay's deployment catalog, so new models can be exposed by refreshing the catalog
instead of changing Reflect. In chat, run `/refresh-model-catalog` to fetch the latest
deployment-aware catalog into `~/.relay/model_catalog.json`.

## Architecture

reflect is built in Go with a modular, layered architecture:

```
reflect/
├── bin/                    # Built binaries (reflect, reflect_bin)
├── cmd/                    # CLI entry point (Cobra + Bubble Tea TUI)
├── internal/
│   ├── engine/             # Agent loop, compaction, self-improvement
│   │   └── lifecycle/      # Self-improvement loop, limits tracking
│   ├── tool/               # 40+ built-in tools with safety layer
│   │   └── codegen_builtins.go  # Code generation templates
│   ├── config/             # Settings, budget tracking, agent personas
│   ├── session/            # Persistence (JSONL, WAL, checkpoints)
│   ├── api/                # HTTP API server
│   ├── daemon/             # Background HTTP/SSE server
│   ├── token/              # Token counting, compression, usage, secrets
│   ├── permissions/        # User approval system with auto-learning
│   ├── hooks/              # Event-driven plugin system
│   ├── mcp/                # Model Context Protocol client
│   ├── intelligence/       # Code intelligence (repomap, memory, planner)
│   ├── multiagent/         # Mission orchestration, parallel execution
│   ├── observability/      # Analytics, metrics, logging, tracing
│   ├── resilience/         # Circuit breaker, rate limiting, retries
│   ├── feature/            # eval, fingerprint, voice, IDE integration
│   ├── bridge/             # External bridges (sessioncapture)
│   ├── provider/           # Provider routing
│   └── system/             # Bus, cron, retention, shutdown
├── docs/                   # Architecture, security, integration docs
└── testdata/               # Test fixtures

Sibling repository (a separate Git repo, checked out alongside this one only for
coordinated development):
├── relay/              # LLM provider runtime
```

### Ecosystem

reflect is the end-user product. It has one runtime dependency:

- **relay** — the LLM provider runtime, consumed through its stable engine facade.

An optional hosted control plane (GrayCode Cloud) is operated separately from
this repository and is not required to build, test, or run reflect.

Reflect builds and tests independently against the published Relay version in
`go.mod`. Setup and CI require only this repository.

For coordinated Relay development, run `make workspace RELAY_DIR=/path/to/relay`
to create a gitignored `go.local.mod` with an explicit local replacement, then run
`GOWORK=off go test -modfile=go.local.mod ./...`. Existing overlays are preserved.
Verify the normal published dependency graph separately with `make ci`.

Cross-repo contracts now live in `internal/contracts` (vendored from the
removed `github.com/GrayCodeAI/eagle` module) so external consumers do not depend
on Reflect internals. They should vendor the needed DTOs from `internal/contracts`
until a published contracts module exists.

Current contract packages (`internal/contracts/`):

- `types` — severity, findings
- `graph` — portable graph vocabulary: nodes, edges, events, provenance
- `agent` — typed subagent spawn DTOs and hook events
- `policy` — permission and policy verdict contracts
- `contracts/review` — normalized review findings, comments, stats, results
- `contracts/verify` — normalized verification findings, stats, reports
- `events` — tool, trace, and usage events
- `harness` — harness evaluation reports and dimension scores

Reflect does not create or modify parent workspaces.

| Component | Repository | Purpose |
|---|---|---|
| **reflect** | This repo | AI coding agent |
| **relay** | [GrayCodeAI/relay-go](https://github.com/GrayCodeAI/relay-go) | LLM provider runtime |

`relay` is the only Go module dependency in the project; it is consumed
through its stable engine facade.

For the consolidated repo map and the current-vs-proposed architecture diagrams, see [docs/architecture/reflect-current-vs-proposed.md](docs/architecture/reflect-current-vs-proposed.md).
For execution-graph ownership, automatic capture seams, and export/sync
commands, see
[docs/architecture/execution-graph.md](docs/architecture/execution-graph.md).

## Development

### Prerequisites

- Go 1.27.2+

### Build & Test

```bash
go build ./cmd/reflect           # Build binary
go test -race ./...           # Run all tests with race detector
make ci                       # Run full CI suite (lint, test, security)
make cover                    # Generate coverage report
```

### Harness profiles

Run `reflect plugin tree` to see the services, tools and commands available in a session. Try `reflect --profile offline exec --ephemeral "Inspect this session"` for a credential-free diagnostic. A named profile can select an installed model or prompt, replace the turn loop and journal, and disable individual tools or commands. [Configure profiles and build a plugin](docs/user-guide/09-plugins.md#harness-profiles). In-process extensions, packages, and prompt templates: [Extensions](docs/user-guide/43-extensions.md), [Packages & templates](docs/user-guide/44-packages-and-templates.md), and [RPC mode](docs/user-guide/45-rpc-mode.md).

Embed Reflect through its [Go, Python and TypeScript SDKs](./sdk/README.md). The [native port comparison](./docs/architecture/deepseek-native-port.md) lists available entry points, tested behavior and outstanding DeepSeek Harness features.

### Coding-agent evaluation

Run `go run ./cmd/reflect eval loop --smoke` for a credential-free coding task.
With a configured model, `reflect eval loop --task all` grades single-file repairs,
and `--suite spec|clarify|all` runs multi-file `Spec2Repo` and
`ClarifyCodeBench` suites across Go and Python, prints aggregate scorecards
with `--scorecard`, and saves the submitted code, transcript and verdict for
each trial.
[Run the harness and add a task](docs/architecture/reflect-harness.md#running-a-coding-agent-evaluation).

### Performance & Benchmarks

Published, reproducible CPU benchmarks (session save/load, repo-map size/tokens)
live in [docs/BENCHMARKS.md](docs/BENCHMARKS.md), recorded with machine + commit so
numbers are comparable across runs. Reproduce with the existing `go test -bench`
targets there; nothing gates releases on them.

Headline numbers (Go 1.26.6, AMD EPYC 7543P, `go test -bench -benchmem -count=3`):

| Benchmark | Result |
|---|---|
| Session save (1000 msgs) | ~790 µs, 256 KB, 2,056 allocs |
| Session load (1000 msgs) | ~5.3 ms |
| Repo-map generate (100-file tree, 2,500 symbols) | ~2.2 ms, ~21.6k est. tokens, ~364 KB |
| Session save (100 msgs) | ~183 µs, 32 KB, 256 allocs |

### Project Structure

reflect follows Go conventions: `cmd/` for entry points, `internal/` for private code, tests alongside source files. See [docs/architecture.md](docs/architecture.md) for details.

## Contributing

We welcome contributions! Please see [CONTRIBUTING.md](CONTRIBUTING.md) for development setup, commit conventions, and the PR process.

Quick start:

1. Fork and create a branch: `git checkout -b feat/short-description`
2. Make changes in small, focused commits
3. Run `make ci` locally
4. Open a pull request

Use [Conventional Commits](https://www.conventionalcommits.org/) for commit messages. Releases are cut by hand from a release PR; see [docs/RELEASING.md](docs/RELEASING.md).

## License

MIT — see [LICENSE](LICENSE) for details.

© 2026 GrayCode AI

## Project version

[`VERSION`](./VERSION) is the single version source. Edit it once, then run
`make version-sync` to regenerate package and OpenAPI metadata. CI and release
workflows run `make version-check` to reject stale metadata. Plain Go builds
also carry the canonical version when run outside the checkout.
