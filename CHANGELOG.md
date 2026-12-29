# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
Releases are cut by hand from a release PR; see [docs/RELEASING.md](docs/RELEASING.md).

> **Version history.** Version 1.0.0, versioned by [`VERSION`](./VERSION), is the first published
> under the `reflect` name and module path `github.com/GrayCodeAI/reflect`. Sections
> labelled `hawk` below are kept as the historical record of the project
> before the rename: `hawk 0.2.0` is the `v0.2.0` tag, which (like `v0.1.0`
> and `v0.1.1`) was built from the `github.com/GrayCodeAI/hawk` module and
> ships `hawk_*` archives; the sections marked "untagged" used an earlier
> numbering that was never tagged. Names in those sections are the names of
> the time (for example Relay was called eyrie, and several companion repos
> have since been retired).

## [Unreleased]

## [0.0.2] — 2026-12-29

### Changed

- Relay comes from its original module, `github.com/GrayCodeAI/relay` v0.0.3, instead of `github.com/GrayCodeAI/relay-go`. The code is the same.

## [0.0.1] — 2026-12-29

Version numbering restarts at 0.0.1. This release follows 1.3.1 and contains everything in it. Installs of 1.x are not offered this version by the update check, so reinstall to move.

### Added

- Control a running `reflect rpc` prompt with `get_state` and targeted `cancel`. Each run has a unique ID and reports whether it completed, failed, was cancelled or stopped early. Control replies can now arrive between streaming events.

- Draft recovery requests Git syncs during publication and flushes changed loose objects and directory entries on Linux. A failed final sync reports uncertainty and preserves the recovery branch.
- Complete an interrupted draft report with `reflect mission recover ID --finish COMMIT`. Mission lineage lists unconfirmed saves and provides the exact command. Confirmation checks the original branch and commit history without replaying the save.
- Preview unfinished worker edits with `reflect mission recover ID --feature FEATURE`. Use `--save PREVIEW_KEY` to keep staged and working versions on a new local branch. Review or test the saved tip with `mission diff` or `mission recheck` and `--recovery COMMIT`.
- Find active and interrupted work in `reflect mission list`. Workers record their checkout before editing, so a fresh process can locate unfinished drafts. Use `reflect mission recheck ID --verify-command COMMAND` to test a saved commit and record a separate result.
- `reflect mission --verify` checks parallel changes together and starts dependent tasks from the verified result. Use `reflect mission diff ID` to inspect the saved candidate, or select an individual feature and repair attempt.
- Review mission attempts, commit IDs, retained worktrees and verification results with `reflect mission lineage ID`. Load a private snapshot of a saved task board with `--from-tasks --task-session ID`.
- Run `reflect tour` offline to review and reverse a sample edit.
- Review inline file changes in chat and ACP. Use `/hunks` to keep or reject individual edits. Rollback checks for later saves.
- Save local file checkpoints with `/checkpoint` or `reflect snapshot create`. A restore saves the current tree first. Use `/checkpoint progress` for a model summary.
- Keep workspace-specific context with `reflect notes`. Compare evaluated models with `reflect models compare` and select one for a single run with `reflect exec --auto-model`.
- Use `reflect exec --verify` to run bounded checks and repairs with structured results.

- Reflect reports working and waiting states to Rove terminal panes over OSC 7501. Approval, question and sign-in labels omit prompts, commands and credentials.
- **ACP session recovery:** `session/load` replays tool calls with their results, without running anything again. New `session/resume` restores a session without replaying it. `session/list` returns ACP v1's fields and filters by folder. Sessions offer their work modes in the ACP v1 form.
- **ACP client MCP servers:** servers in `mcpServers` join the session, and their tools ask for permission. Reflect tells the user about each server it can't use.
- **`stop_reason`** in `reflect exec` output, daemon chat responses and RPC `agent_settled` events says why a turn ended early.

### Changed

- `get_state` in `reflect rpc` reports the actual Reflect version.
- Version numbering restarts at 0.0.1, including the Python and TypeScript clients. All 1.x versions are retracted for `go install`.
- Updated Relay to v0.0.1 under its new module path, `github.com/GrayCodeAI/relay-go`. Models without a listed price now show an unknown price instead of appearing free, and interrupted or malformed streams end with an error.
- Opening a folder leaves `AGENTS.md` alone unless `REFLECT_AUTO_INIT=1` is set. Named session restores create a new session, preserving the original.
- Esc interrupts active turns, local checks, snapshots and council requests. The session records tool calls and results for recovery after interruption.

- `reflect exec` and `reflect -p` exit with an error when the turn ends before the request is finished: at a turn, usage or output limit, in a loop, or with checks still failing. They used to report success.
- ACP prompts that fail return a JSON-RPC error instead of the stop reason `refusal`.

### Security

- Updated `github.com/gobwas/ws` to 1.6.0 (GO-2026-7150, unbounded memory use while decompressing).
- Reflect no longer sends a prompt to another provider when the selected one is Ollama or one of your `custom_providers` and can't be used, for example because its key is missing. It stops and says so. It used to switch to any configured provider, cloud ones included, without telling you.

### Fixed

- `BatchExec` submits to `claude-sonnet-5-6` by default. The previous default model was retired, so batches without a `model` failed. The default output limit is now 16,000 tokens, which leaves room for thinking.
- `reflect review run` handles first reviews, initial commits and merges. Failed or malformed model checks leave a retryable failed review, with any findings from the checks that finished.
- Review commands accept unique commit prefixes and reject unknown checks. Only complete reviews with open findings are eligible for fixes.
- `reflect review refine` keeps fixes on a separate branch and reviews each new commit. Fixes that produce no committed changes leave the original review open.
- Named session checkpoints keep distinct labels even when the labels contain punctuation or non-ASCII text. Existing checkpoints remain readable by their original name.
- Session search reports refresh errors and preserves the previous index if a rebuild fails. A missing full-text table is repopulated on the next refresh.
- File recovery suggestions retain the real path from wrapped filesystem errors, including hidden folders and names with spaces.
- Homebrew and Nix release tooling rejects duplicate checksums for the same archive and accepts binary checksum markers.
- Missions keep review branches and unfinished edits. Repairs rerun verification on each new commit, and failing prerequisites block dependent work. Background workers respect the selected autonomy mode. Ctrl+C stops verification and its child processes.
- An interrupted `reflect spec run --best-of` reports the candidate worktrees. A failed merge keeps the verified winner for inspection. Reflect also stops if the target branch changes or the main checkout becomes dirty.
- Esc and Ctrl+C stop background loops, spec tasks and parallel workers from the idle chat prompt. Parallel workers start from the current commit and report their individual worktree locations.
- Worktree creation refuses occupied paths. Cleanup leaves modified, locked and replaced checkouts intact.
- Recovery keeps completed writes when a later tool in the same batch is interrupted. A missing result is marked unknown before the next prompt. Recovery also respects open sessions and protects unsaved journals from reuse.
- `reflect verify` requires trust before running discovered project scripts. A recognized failure or empty suite fails verification even when the runner exits zero.
- `/run`, `/test`, `/lint` and shell commands keep the chat responsive to permission prompts, Esc and Ctrl+C. Cancelling a command keeps your draft. Tests use the process exit status, even when successful output contains the words “exit code”.
- Direct shell commands stop their child processes on timeout, bound captured output and show failed exit codes alongside diagnostics. Failed commands entered with `!` or in shell mode no longer start an agent turn.
- `reflect exec --worktree` preserves uncommitted edits and reports where to find them. Memory statistics and retrieval queries now stay in project-specific state outside the checkout.

- `reflect exec --output-format json` exits 1 when the run fails. It used to exit 0.
- `"tools": true` in a `custom_providers` entry no longer makes every chat with that provider fail.
- `reflect -p` starts without the model catalog when the selected provider is one of your `custom_providers`.
- ACP `session/load` works in the folder the client names. It used to stay in the folder the session was saved with.
- Asking the council no longer limits the rest of the session to one turn.
- Missions no longer count a worker, a validation or a plan that was cut off as finished.

## [1.3.1] — 2026-12-15 (previous numbering)

### Security

- **Cosign Sigstore verification for pinned skill bundles:** `plugin.InstallPinned` now verifies `sigstore_bundle_url` signatures with `cosign verify-blob` against the `GrayCodeAI/graycode-skills` OIDC identity whenever `cosign` is installed, and fails closed when `REFLECT_REQUIRE_SKILL_COSIGN=1` is set without `cosign` or a Sigstore bundle URL.
- **Full directory tree drift verification:** `reflect skills verify` now recomputes the canonical SHA-256 tree digest across every file in a pinned skill directory (catching tampered scripts or added/removed files, not only `SKILL.md`).

### Fixed

- **Nix `flake.nix` packaging:** replaced the broken `vendorHash = null` build definition and wrong `ldflags` symbol with a reproducible prebuilt binary flake fetching verified GitHub release archives (`x86_64-linux`, `aarch64-linux`, `x86_64-darwin`, `aarch64-darwin`) via real SRI SHA-256 hashes, plus `packaging/nix/update-flake-hashes.py` and unit tests.
- **Release docs & compatibility matrix:** updated `README.md`, `docs/RELEASING.md`, `packaging/homebrew/README.md`, and `testdata/compatibility-matrix.json` for Reflect `v1.3.1`, Relay `v1.2.0`, Homebrew tap (`GrayCodeAI/homebrew-tap`), and Nix flake installation.

## [1.3.0] — 2026-12-15 (previous numbering)

### Added

- **Visual Mockup Diffing & Cloud Mockup Review Links:** added pixel-level PNG diffing, annotated diff overlay generation, structural HTML diffing, baseline snapshots (`SpecMockup` actions `baseline` and `diff` plus auto-diff on `verify`), and read-only review bundle publishing (`reflect cloud mockup publish <slug> [file]`) in `internal/mockup/diff.go`, `internal/tool/spec_mockup.go`, and `internal/platform/cloud/mission.go`.
- **Zero-Trust Isolated Container / MicroVM Sandboxes per Child Worktree:** hardened Docker sandbox presets (`--read-only`, `--cap-drop ALL`, `--security-opt no-new-privileges:true`, `--pids-limit 256`, `--memory 2g`, `--cpus 2`, `--tmpfs /tmp:rw,noexec,nosuid,size=256m`) with linked-worktree gitdir mounts (`ResolveLinkedWorktree`), added `workspace.ContainerWorkspace` wired into `profileWorkspace` (`shell.sandbox`), expanded `AgentTool` sandbox schema (`auto|os|bwrap|seatbelt|docker|microsandbox|off`), and wired `workspace.RunWorktreeSetupHook` into `spawnSubAgent` and `RunBestOfN`.
- **Unified Multimodal / Voice Input Pipeline:** added `internal/stt/whisper.go` (`WhisperCLITranscriber`, cross-platform `AudioCaptureCommand` for `sox`/`arecord`/`ffmpeg`, `TranscribeWithFallback`, `RecordAndTranscribe`), refactored `/voice` onto `internal/stt`, and added `POST /v1/sessions/{id}/voice` in the daemon API.
- **Cross-Repo Coordinated Multi-Session Workspaces:** added `internal/multiworkspace/` (`.reflect/workspace.json` manifest discovery/validation, atomic transactional multi-repo worktree creation with automatic rollback on failure, cross-repo status) exposed via `reflect workspace init|status|branch` and `/workspace`.
- **Adaptive Routing & Live Prompt-Cache Hit-Rate Telemetry (`relay v1.2.0`):** upgraded `github.com/GrayCodeAI/relay` to `v1.2.0`, wired opt-in `REFLECT_ADAPTIVE_ROUTING=1`, exposed `(*Gateway).CacheTelemetry()` and `RouteTelemetry()` in `reflect doctor`, and propagated `cachedInputTokens`, `cacheCreationInputTokens`, and `ttftMs` on Cloud usage uploads (`cmd/exec.go`).
- **Cloud-Synced Mission Control & Persistent Superagent Attention Queue:** added atomic `superagent.FileStore`, `NewPersistentEngine`, `ResolveTicket`, daemon `POST /v1/superagent/attention/{id}/resolve`, and GrayCode Cloud sync commands (`reflect cloud mission heartbeat|attention|poll`).
- **Signed & Pinned Skill Bundles:** added `plugin.InstallPinned` (`reflect skills install <name>@<version>`) verifying bundle SHA-256, canonical tree SHA-256, `SKILL.md` SHA-256, and security scans before atomic lockfile pinning; added `reflect skills verify [--scope user|project|all]` and project-scope parity in `Remove`/`InstalledSkillInfo`.
- **Distribution Packaging & IDE Extensions:** added reproducible `flake.nix`, Homebrew formula generator (`packaging/homebrew/generate-formula.py`), npm platform package pack verification (`packaging/test_npm_packages.mjs`), and ACP-powered IDE extensions for VS Code (`editors/vscode/`), Zed (`editors/zed/extension.toml`), and JetBrains (`editors/jetbrains/acp-server.json`).

### Security

- Bounded patch/entry batch sizes and removed unchecked capacity arithmetic in `TimelineStore.PatchTasks` and `SpecInterviewTool.Execute` (clearing CodeQL `go/allocation-size-overflow` alerts #228 and #229).

## [1.2.1] — 2026-12-15 (previous numbering)

### Changed

- Adopted `relay v1.1.0` DeepSeek engine facade helpers in production hosts: `gateway.NormalizeAPIKey` pre-validation in `PersistAPIKey`/`SaveCredential`, `gateway.CollectHostEnvironment` host summary in `reflect doctor`, `engine.ContextPressureTracker` + `engine.EstimateMessageTokens`/`EstimateToolsTokens` in context budgeting and compaction tracking, `engine.RequiredImageOffload` byte+count caps in image offloading, and `engine.NormalizeFailure`/`ErrorChain` image-overflow recovery in `stream.go` and `gateway`.

## [1.2.0] — 2026-12-15 (previous numbering)

### Added

- **Iterative `/spec`, child worktree, & Beast Mode Waves 1–3**: interactive `/spec` interviews with CAPA clarification memory, ephemeral live-reloading HTML mockup server (`internal/mockup/`) with Playwright visual self-check, slice-by-slice build + `--parallel` DAG worktrees + `--best-of N` candidate patch competition (`internal/engine/best_of_n.go`), `/spec restart --stash` archive & learnings carry-forward, `/children compare|diff|merge|drop`, token-budgeted `<repo-map>` child seeding, multi-language `Spec2Repo` & `ClarifyCodeBench` eval suites (`--suite` / `--scorecard`), and `reflect web` mission control (Turn Outline, Superagent Attention Queue, and session ZIP export).
- **DeepSeek Harness & Superagent parity**: `StrReplaceEditor`, `RepeatToolGuard`, `FSObservationTracker`, head/middle/tail tool-result pruning at >=70% context budget + image offloading, fail-closed `WriteBehind` checkpoints, `TimeContext`/`TmuxContext`/`@session:` references, `Present` deliverables + private-index per-turn `git write-tree` workspace diffs, `Timeline`, bounded `Ralph`, `GoalRoundDriver`, `SessionList`/`SessionControl`, `action-card` parsing, Claude/Codex `hooks.json` bridges, GitHub/GitLab `Forge` tool, `ExportSessionZIP` & daemon `/outline`/`/export` routes, interrupted-run recovery, `superagent.Engine` + HMAC-SHA256 webhook intake (`/v1/webhooks/trigger`, `/v1/superagent/attention`), linked-worktree `.git` sandbox rules, launch-env/proxy `reflect doctor` checks, and `/goal` + `/sidechat` slash commands.

### Changed

- Pinned `github.com/GrayCodeAI/relay` to `v1.1.0` with updated compatibility matrix (`reflect 1.2.0` + `relay 1.1.0`).

## [1.1.0] — 2026-12-08 (previous numbering)

### Added

- Profiles can add service rows from native Go plugins and installed packages. Reflect checks dependencies before startup, rolls back failures and closes consumers before providers. In chat, `/plugins services` and `/plugins unload ID` manage live services.
- Reflect sessions can select model, prompt, turn loop, journal, tools and extensions through ordered plugin profiles. `reflect plugin tree` shows the effective configuration. Installed packages can supply profile bundles and custom Go launchers can register native services.
- `reflect eval loop` can grade single-file Go repairs, run a credential-free smoke task, and save the submitted source, transcript, tool events and verdict for each trial.
- The `ssh` profile works in a remote checkout over SSH through the sandboxed `reflect-ssh-workspace` helper, while the model connection and session history stay local. Sessions are pinned to their workspace, and resuming one from a different workspace is refused. See `docs/user-guide/ssh-workspace.md`.
- The daemon web UI previews documents (OOXML, and PDF pages when `pdftoppm` is installed) and opens per-session web terminals.
- A team task board tool lets agents share and track tasks within a session.
- `reflect plugin marketplace generate` builds a sorted marketplace index from local packages without fetching repositories or running plugins.
- `REFLECT_SKILLS_INDEX` points `reflect skills search` and `trending` at another index, given as an `https://` URL or a local file.

### Changed

- CI fails on unreachable code outside the public API; about 380 unreachable internal functions were removed, with no behaviour change.

### Fixed

- `reflect skills search`/`trending` and `/skills` no longer fail with a bare "registry unavailable" when the default index is unpublished: the error names the index and status and suggests `reflect skills install <owner/repo>` or `REFLECT_SKILLS_INDEX` (#393).

## [1.0.0] — 2026-12-01 (previous numbering)

### Added
- Plan → Build → Review chat controls, `/plan` with a saved per-conversation plan, and an optional advanced `/spec` workflow.
- A compact Reflect wordmark with a fading water reflection in the original terminal layout.
- **Release process and guards**: `docs/RELEASING.md` (release PR checklist, tag protection, what the release workflow publishes, how to verify a release, status of every distribution channel); `scripts/check-release-tag.sh`, used by the release workflow and `make release-check`, refuses a tag that is not `v` + `VERSION` or has no `CHANGELOG.md` section; `make release-snapshot` builds every archive locally without publishing or signing.
- **windows/arm64 release archives**: GoReleaser and the CI build matrix now cover all six linux/darwin/windows × amd64/arm64 targets.

### Changed
- Reflect and Relay are documented as independent projects with separately pinned builds and releases.
- Reflect pins Relay v1.0.0, the first stable release of the provider runtime.
- The module, CLI, environment variables, state paths, integrations and packaging now use Reflect, backed by the renamed Relay module; Go 1.27.2 is required.
- The project version resets to the value in `VERSION`. Runtime defaults embed it, and package/API metadata is generated from it with CI drift checks. Historical hawk tags remain intact; explicit tags are required for the reset series.
- **Release workflow can publish**: it installs syft for the SBOMs, signs `checksums.txt` inside GoReleaser with cosign keyless signing (`checksums.txt.sigstore.json`), re-verifies the published signature, takes the release notes from this file, builds with `GOWORK=off` and `-trimpath`, and drops the unused `packages: write` permission and sibling checkout.
- **Binary size budget enforced**: `make size-check` fails above `SIZE_LIMIT_MB` (70 MiB; linux/amd64 is 59.6 MiB today) and CI runs it instead of only warning above 98 MB.
- **`make release` no longer publishes** from a workstation; releases come only from the tag-triggered workflow.
- **npm scaffolding kept unpublished**: packages are marked `"private": true` with the correct MIT license, and assembly stamps the meta package and its `optionalDependencies` and reads GoReleaser v2's output paths. Nothing is published to npm.
- **Dependency renamed eyrie → relay**: reflect now depends on
  `github.com/GrayCodeAI/relay v1.0.0` (the provider runtime was renamed).
  All imports, env vars (`EYRIE_CONFIG_DIR` → `RELAY_CONFIG_DIR`,
  `EYRIE_MODEL_CATALOG_PATH` → `RELAY_MODEL_CATALOG_PATH`), boundary-guard
  scripts, ecosystem manifest entries, docs, and internal identifiers were
  renamed to match. User state paths move from `~/.../eyrie/provider.json`
  to `~/.../relay/provider.json`.
- **Makefile lint pin matches CI**: `make lint`/`lint-fix`/`setup` install `golangci-lint@v2.1.0` (was `@latest`), the same version CI enforces.
- **Docs truth and housekeeping**: SECURITY.md/CONTRIBUTING.md now describe the actual Go toolchain (golangci-lint, go vet, govulncheck) instead of the polyglot template's ruff/mypy/pip-audit/pnpm-lock language, CONTRIBUTING documents `make setup`/`boundaries`/`test-10x`/`smoke`, and the planning docs (`SPEC_DRIVEN_PLAN.md`, `SPEC_DRIVEN_PHASE2_PLAN.md`, `internal/engine/REFACTOR_PLAN.md`) moved to `docs/plans/`.

### Security
- **Reachable dependency advisories cleared**: OpenTelemetry 1.47, `gobwas/ws` 1.5, `klauspost/compress` 1.20.2 and a patched `gorilla/websocket` replace versions with reachable vulnerabilities; `govulncheck ./...` now reports zero reachable issues.
- **Scorecard module advisories cleared**: gRPC 1.85, `x/net` 0.63 and `x/crypto` 0.59 replace versions flagged by OSV. Release and compatibility builds use Go 1.27.4, workflow tokens are scoped to the jobs that need write access, and Dependabot keeps module and action pins current.
- **`install.sh` verifies releases fail-closed**: with cosign installed it verifies `checksums.txt.sigstore.json` against the exact release-workflow identity and aborts on a missing or invalid signature; without cosign it warns and reports the signature as not verified, and `REFLECT_REQUIRE_COSIGN=1` makes cosign mandatory. The SHA-256 check always runs, flags are parsed strictly (unknown flags exit 2), and known hawk-era tags are refused.
- **GitHub Action installs signed release archives** through `install.sh` with cosign required, instead of building an unverified `curl | tar` source tarball; `reflect-version` accepts a release version with or without `v`, or `latest`, and Go is no longer needed.
- **systemd unit**: runs as a dedicated `reflect` user with state in `StateDirectory`/`CacheDirectory` (the old `%h` paths were hidden by `ProtectHome=true`), reads the daemon API key from an `EnvironmentFile` instead of the command line, and links the troubleshooting guide instead of a dead domain.
- **Session lock TOCTOU eliminated**: `AcquireLock`'s stat → stale-if->5min → remove → O_EXCL dance could delete a live lock on misjudged staleness and let two instances open the same session. Mutual exclusion now uses an OS advisory lock (`gofrs/flock`, promoted to a direct dependency); a crashed holder's lock is reclaimed instantly because the kernel drops the flock at process death. The lock file keeps PID/timestamps purely as diagnostics.
- **Hardened atomic writes for state files**: global settings, checkpoint file contents and restores, handovers, and named checkpoints now go through `internal/safewrite` (same 0600 mode as before, plus fsync+rename atomicity and symlink refusal at the destination).
- **Dead shell-injection surface removed**: `AssumptionTracker.VerifyCommandSucceeds` ran caller-supplied strings through `sh -c`, bypassing the permission stack; it had zero callers and is deleted. `SelfHealer.RunScript` no longer shell-evaluates the script path (double evaluation) and invokes it directly via `/bin/sh`.

### Fixed
- Git snapshots now keep a separate history for each project. Earlier versions shared a history across projects. To inspect those older commits, run `git --git-dir="<state-dir>/snapshots/.git" log --stat`, using your Reflect state directory for `<state-dir>`.
- The shell installer stages each upgrade under the install prefix. A failed launcher replacement preserves the previous launcher and cleans up its temporary files.
- Simple greetings stay conversational without listing files or reading project instructions, including after earlier tool use; real requests such as "Hi fix bug" keep their tools.
- Batch tool execution now runs post-processing, redaction, and completion hooks and emits one final result per call.
- Plan and Review modes enforce read-only execution even after tool discovery. Loading a local skill uses its read-only permission policy.
- Installed plugin MCP servers and skills are discovered through the normal trust boundary; MCP child processes outlive the handshake timeout.
- Startup credential checks use the active provider and invocation settings, including custom gateways.
- **Engine subprocesses are bounded and observable**: experiment-loop rollback, auto-commit git calls, and post-edit syntax validators (`go vet`, `python3`, `node`, `npx tsc`) ran on `context.Background()` with ignored errors; they are now time-bounded and log failures instead of discarding them.
- **Memory and config failures no longer silently dropped**: stream-loop memory persists (assistant learnings, skills, conversation summaries, insights) and the self-improve lesson store log failures via slog, corrupt lesson stores are reported, and the config panel surfaces failed `provider` setting saves instead of ignoring them.
- **Session snapshots survive restarts**: a fresh snapshot store now loads its on-disk index before pruning or allocating IDs, restore removes untracked files and stale git index locks, and undo is scoped to the current project so it cannot restore another project's backup.
- **Batch cannot bypass permissions**: batched read-only calls now go through the session's permission check (never-allow, disallowed tools, allowed directories, spec stage) instead of running outside the per-call pipeline.
- **Cascade routing is race-free**: role and default-model selections are read under one lock, with `SetRoles`/`SetDefaultModel` updating them atomically.
- **Review comments point at real file lines**: rule matches in diff hunks are translated through the hunk offset before being reported.
- **Session search is confined and literal**: caller-supplied workspace filters are checked against the caller's authorization scope, LIKE wildcards are escaped, and punctuation is stripped from FTS terms.
- **Long session lines no longer break previews**: session preview and model detection tolerate multi-megabyte lines instead of failing at 4 KiB.
- **Browser and screenshot tools honor cancellation**, including full-page screenshots; `go vet`, repomap git calls, session indexing and catalog refresh check contexts.
- **Smaller tool fixes**: auto-import grouping, module-aware import resolution in `impact`, patch/file-edit fuzzy matching, spec DAG/delta merging, and backup timestamp/prefix handling.
- **Watcher and ACP tests are environment-robust**: fsnotify tests skip when the host cannot allocate an inotify instance, and the ACP session-list test no longer assumes a particular session ordering.

### Removed
- **Homebrew publisher and install instructions**: the `brews` stanza (deprecated in GoReleaser v2) targeted a `GrayCodeAI/homebrew-tap` repository and token that do not exist; the README no longer offers Homebrew or npm installs.
- **`flake.nix` and its `.envrc`**: the flake depended on five deleted repositories and could not evaluate.
- **ast-grep configuration** (`sgconfig.yaml`, `rules/`, lefthook hook): ast-grep never discovered the config and CI never ran it.
- **BREAKING — `reflect credentials migrate` removed**: the subcommand, its man page entry, and the `MigrateEnvFileCredentials` wrappers are gone, and `reflect path` no longer reports legacy `~/.reflect/env` / `~/.reflect/.env` files. Save keys through `/config`.
- **BREAKING — settings model/provider migration removed**: `LoadSettings` no longer moves `model`/`provider` from `settings.json` into Relay's `provider.json`, and `SetActiveSelection` is deleted. Stale `model`/`provider` values left in `settings.json` are now ignored on load (Relay's selection wins; `--settings` overrides still apply); select the model in `/config`.
- **BREAKING — startup provider-secrets migration removed**: print/REPL/watch/TUI startup no longer calls `MigrateProviderSecrets`, and the method is dropped from the gateway `CatalogMaintenance` interface. `reflect path` still fails when `provider.json` holds secrets; remove those fields manually.
- **BREAKING — `shared/types` guards removed**: `scripts/check-shared-types-imports.sh`, the `contracts-guard` make target, its lefthook and CI steps, and the matching testaudit checks are deleted because the package no longer exists. The ecosystem boundary guards still block `reflect/internal` imports.

## [hawk 0.2.0] — 2026-07-13

### Changed
- **Reflect/Relay production boundary completed**: Reflect owns the product face,
  sessions, tools, permissions, and public schemas while Relay v0.2.1 (then
  named eyrie; relay itself has only tagged v0.0.1) owns
  credentials, catalog resolution, provider transport, resilience, and usage
  telemetry behind the stable `relay/engine` facade.
- **Provider routing and usage attribution hardened**: resolved route changes,
  continuation segments, and terminal usage are propagated without duplicate
  accounting, and production Relay calls use exactly one resilience layer.
- **Daemon conversations are durable**: JSON and SSE chat requests create or
  resume persisted sessions, expose stable session IDs, preserve metadata, and
  distinguish invalid, missing, and corrupt state.
- **Release and supply-chain gates strengthened**: exact ecosystem Gitlinks,
  module/tag parity, Trivy enforcement, public-module builds, SBOM generation,
  and cross-platform artifacts are part of the release path.
- **Fixed `/mode auto` misclassifying plain English as shell commands**: `shellmode.ClassifyInput` trusted `exec.LookPath(firstWord)` alone, so any sentence starting with a word that's also a real Unix binary (`make sure this works`, `find the bug in this file`, `kill the old branch`, `sort out the imports`...) was silently executed as a shell command instead of being sent to the model — confirmed 18 of 20 sampled sentences misclassified before the fix. Now a curated allowlist of unambiguous dev-tool names (`git`, `npm`, `docker`, `ls`, `cat`, ...) is trusted immediately, while every other PATH match requires real shell-syntax evidence (a flag, a path, a file extension, or an operator like `|`/`>`/`&&`) before being trusted as a shell command — matching the same ambiguity Warp's own terminal autodetect documents and resolves with a user-configurable denylist.
- **Permission system unified into two independent axes**: the old `PermissionMode` (`default`/`acceptEdits`/`bypassPermissions`/`dontAsk`/`plan`) is removed. `/autonomy` now controls the 5-tier trust ladder (`Always Ask`/`Scout`/`Builder`/`Operator`/`Autonomous`, bare `/autonomy` opens a picker), and `/spec` controls an independent, orthogonal spec-driven workflow gate (`Specify → Plan → Tasks → ApproveImplementation`, bare `/spec` opens a picker) that blocks Write/Edit/Bash regardless of trust tier — including at Autonomous. Fixes a real bug where the old Plan Mode's write-block could be silently bypassed at high autonomy tiers, since tier and mode were checked independently with no ordering guarantee.
- **Fixed `PermissionService.SetAutonomy`/`Autonomy()`**: previously wrote to/read from a shadow field the permission engine's `CheckTool` never consulted, meaning autonomy tier changes may not have reliably taken effect. Now both read/write the same `PermissionEngine.Autonomy` field the check logic uses.
- **`--permission-mode` CLI flag removed**; `--dangerously-skip-permissions` unchanged (now maps to the Autonomous tier). New `--dry-run` flag added as an unconditional kill switch (deny every tool call, regardless of tier or spec stage) — replaces `dontAsk`'s hard-lockout role.
- **Version re-baselined to `0.1.0`** across `cmd/reflect/main.go`, `cmd/daemon.go`,
  `flake.nix`, `.github/workflows/release.yml`, and the `update`/daemon test suites, aligning reflect
  with the rest of the GrayCodeAI ecosystem (`relay`, `shrike`, `harrier`, `kestrel`, `merlin`).
- **Architecture boundary hardening**: Reflect now owns runtime request/response DTOs, transport config/provider seams, and review/verification product-boundary contracts, with `relay/client` usage restricted to internal adapters and guarded in CI.
- **`shared/types` removed**: Reflect no longer ships the old shared type path, and local boundary checks now block any attempt to reintroduce it.

### Added
- **Spec-driven workflow (`/spec`)**: independent, orthogonal permission gate that walks the model through `Specify → Plan → Tasks`, writing real `spec.md`/`plan.md`/`tasks.md` files to `.reflect/specs/<slug>/`, and requires explicit `ApproveImplementation` approval (always prompts, at any trust tier) before Write/Edit/Bash unlock. The approval prompt shows the actual written content, not a blind yes/no.
- **`/autonomy` and `/spec` picker overlays**: bare `/autonomy` or `/spec` opens an arrow-key-navigable, filterable picker (Esc/Enter) instead of requiring subcommand syntax; typed subcommands (`/autonomy tier scout`, `/spec status`, etc.) still work.
- **Watch mode (`--watch`)**: file-watcher loop that acts on `AI!` (do-now) and `AI?` (answer) code comments. Off by default.
- **GitHub Action** (`.github/actions/reflect`): interactive mode on `@reflect` mentions, automation mode on labeled issues/PRs, and skill dispatch for `/`-prefixed prompts.
- **Messaging gateways**: opt-in Telegram, Discord, and Slack gateways on the daemon for chatting with reflect from messaging apps.
- **AST repo-map** (`internal/context/repomap`): structural repository map for richer model context.
- **Auto codebase analysis on first run** (`internal/autoinit`): opt-in seeding of project context.
- **Auto-lint / auto-fix cycle**: runs the matching linter after edits and iterates on fixes with bounded retries (opt-in).
- **Image / multimodal context** (`internal/engine/vision.go`): feed screenshots/images to vision-capable models.
- **Plan & Explore sub-agent modes**: read-only `plan` (task decomposition) and `explore` (codebase investigation) modes; explore supports `quick`/`medium`/`very-thorough` thoroughness budgets.
- **Persona `color` and `hooks`**: per-agent display color and lifecycle hook (`pre_run`/`post_run`) fields.
- **YAML agents & eval tasks**: define personas and eval tasks in YAML alongside markdown personas.
- **IT-managed policy tier** (`internal/context/rules.go`): non-excludable org-policy rule tier with highest precedence; strips HTML comments from rule files.
- **SQL exploration tool** (`internal/tool/sql.go`): read-only database exploration tool.
- **Conventional-commit generation**: `SmartCommit` and the diff summarizer produce Conventional Commit messages from staged changes.
- **Durable workflows + named checkpoints** (`internal/multiagent`): LangGraph-style resumable workflows with named, persisted step boundaries.
- **Human-in-the-loop approval gates** (`internal/engine/approval_gate.go`): durable approve/reject gates within workflows.
- **Structured output** (`internal/engine/structured_output.go`): JSON-Schema-constrained responses, validated and retried once on mismatch.
- **MCP WebSocket transport** (`internal/mcp/ws.go`): opt-in WebSocket transport in addition to stdio/HTTP.
- **`GET /v1/ready`**: dependency-aware readiness endpoint on the daemon.
- REPL magic commands (%reset, %undo, %tokens, %history, %copy, %save, %compact, %model, %clear)
- Prompt cache keep-alive pings
- Unified finding/severity contracts now live in `eagle/types`

### Added — Round 2 ecosystem improvements (2026-06-01)
- **Cavecrew personas** (`internal/multiagent/agents`): three new
  built-in personas built into GrayCode Reflect
  (`cavecrew-investigator`, `cavecrew-builder`, `cavecrew-reviewer`).
  Each enforces a strict output format so downstream agents can parse
  outputs mechanically:
  - `cavecrew-investigator`: `path:line — symbol — note`, max 6 words per note
  - `cavecrew-builder`: hard-refuses tasks touching 3+ files
  - `cavecrew-reviewer`: severity emoji (🔴/🟡/🔵/❓) at the start of every line
  Exposed via `CavecrewPersonas()` helper and `EnsureCavecrew()`
  registry method; `BuiltinPersonas()` returns 21 (was 18).
- **`internal/safewrite`** package: hardened atomic file-write utility
  native GrayCode hardened atomic writes. Refuses symlinks at destination
  and parent, refuses paths that escape via `..`, opens with
  `O_NOFOLLOW` via `golang.org/x/sys/unix`, writes to a temp file
  with mode 0600, syncs to disk, then atomically renames. `ErrSymlinkTarget`
  and `ErrPathEscape` sentinel errors.
- **`internal/jsonc`** package (since removed): JSON-with-Comments parser and
  `ValidateClaudeSettings` validator, native GrayCode settings
  parser and `validateHookFields`. Accepts `//` and `/* */` comments
  plus trailing commas in objects and arrays. Validates Claude Code
  `settings.json` fields (model, permissions, hooks, mcpServers,
  env) with type checks and value validation.
- **`internal/permissions/verdict.go`** (since removed): unified `PermissionVerdict`
  type with Risk levels (`RiskLow`, `RiskMedium`, `RiskHigh`,
  `RiskBlocked`). Helpers: `Allow`, `Deny`, `RequireApproval`. Additive
  change — existing `GuardianDecision` is unchanged.
- **`internal/providers`** package (since removed): PROVIDERS matrix (34 entries)
  native GrayCode PROVIDERS matrix. Each
  entry describes an AI coding agent (Claude Code, Cursor, Codex,
  Aider, etc.) with install mechanism and detection probes. Probe
  kinds: `command` (PATH), `dir` (filesystem), `vscode-ext`,
  `cursor-ext`, `macapp`, `jetbrains-plugin`. API: `Get(id)`,
  `All()`, `Hard()`, `Detect()`. `Soft: true` means detection is
  best-effort; soft providers are excluded from auto-detect.
- **`internal/session.GainTracker`**: per-session gain event recording
  in a new `gains` SQLite table inside the session store. Each event
  captures original/compressed byte + token counts, mode/tier/model,
  and a command label. API: `Record`, `AggregateForSession`,
  `ListForSession`, `PruneForSession`. Scoped to a single session so
  callers can selectively compact their own history. Companion to
  shrike's `internal/tracking.Tracker` (shrike tracks globally, reflect tracks
  per-session).

### Added — Production Hardening (top-50 OSS parity)
- **Stricter linting**: `.golangci.yml` v2 config enabling `errcheck`, `staticcheck`,
  `gocritic` (diagnostic + performance), `unused`, `ineffassign`, `misspell`, `noctx`,
  `bodyclose`, `unconvert`, `whitespace`, with `govet enable-all` (minus `fieldalignment`).
- **CI parity**: race-detector tests with coverage upload, golangci-lint v2 action,
  `govulncheck` and `gosec` security scans, multi-platform build matrix
  (linux/darwin/windows × amd64/arm64), benchmark job on PRs.
- **Makefile** with standard targets: `build`, `test`, `test-coverage`, `test-10x`,
  `lint`, `fmt`, `vet`, `security`, `bench`, `clean`, `install`, `release`, `help`.
- **Container**: Dockerfile uses `tini` init, embeds tzdata, verifies deps, runs as
  non-root.
- **Repository hygiene**: `.editorconfig` for cross-editor consistency and
  `CONTRIBUTING.md` with the full contributor workflow.

### Fixed — Correctness
- 240+ unchecked error returns hardened across `session`, `engine`, `tool`, `config`,
  `auth`, `cmd`, `daemon`, `diffsandbox`, `analytics`, `cmdhistory`, `container`,
  `eval`, `fingerprint`, `update` packages.
- Dead-code removal: 13 unused declarations removed (caught by the `unused` linter).
- Real bugs fixed where `append` results were silently discarded
  (`mcp/server.go`, `repomap/depgraph.go`, flagged by `staticcheck SA4010`).
- `session` package is now fully `errcheck`-clean, protecting persistence integrity.

### Tests
- `auth` package coverage raised from ~18% to ~71% with table-driven tests covering
  every code path.
- `update` package coverage raised from ~22% to ~92% with full HTTP mocking, including
  error paths (server failure, invalid JSON, unreachable host) and `Summary()` rendering.

## [hawk 0.4.0, untagged] — 2026-05-05

### Added
- **Exec Subcommand**: `reflect exec "prompt"` — full engine non-interactive mode with `--output-format json`, `--auto` autonomy levels, `--worktree` isolation, `--agent` personas, `--session-id` resume, stdin piping
- **Daemon Server**: `reflect daemon start/stop/status` — background HTTP server with JSON + SSE streaming on `/v1/chat`, `/v1/health`, `/v1/sessions`
- **Mission Mode**: `reflect mission "prompt"` — multi-agent orchestration decomposing work into parallel features executed in isolated git worktrees. `--dry-run` for planning only
- **Session Search**: `reflect search "query"` — full-text search across all saved sessions with `--json` output
- **Custom Agents**: `reflect agent list/create/show/remove` — markdown persona definitions in `~/.reflect/agents/` with YAML frontmatter (name, description, model)
- **Snapshot System**: Shadow git tracking of every file change. `reflect snapshot list/restore/diff` + `/snapshot` slash command. Auto-snapshots on every Write/Edit tool call
- **Waza Workflows**: `/think` (plan before code), `/hunt` (root-cause diagnosis), `/check` (pre-ship review with auto-fix), `/design` (screenshot-driven UI iteration)
- **Structured Compaction**: Summary template with Goal/Constraints/Progress/Files/Decisions/Errors/Instructions/Next sections for better intent preservation
- **Doom Loop Detection**: Lowered threshold to 3 (from 4). Two-tier escalation: first detection injects redirect prompt, doom loop hard-stops with "ask user for help"
- **Session Persistence for exec**: All exec runs saved to `~/.reflect/sessions/` and searchable via `reflect search`

### Packages Added
- `mission/` — Multi-agent orchestration with worktree-based parallel workers
- `daemon/` — HTTP server with session factory, SSE streaming, PID file management
- `agents/` — Markdown persona loader with frontmatter parsing
- `snapshot/` — Shadow git repository for granular file-level undo

### Inspired By
- Factory Droid v0.117.0 (exec mode, daemon, mission orchestration, custom agents)
- OpenCode (structured compaction, snapshot system, doom loop escalation)
- Waza by tw93 (engineering-habit workflows: think, hunt, check, design)

## [hawk 0.3.0, untagged] — 2026-05-03

### Added
- **Model Cascade Router**: Cost-aware routing that classifies prompts and selects optimal model tier (simple→Haiku, debug→Sonnet, generation→Opus). Supports frugal mode for aggressive cost savings. Tracks routing decisions for analytics.
- **Dynamic max_tokens**: Adaptive output budgets based on task type and recent tool-call patterns. Reduces output token costs 15-25% by not over-allocating.
- **Cheap Compaction Model**: Conversation summaries now use the cheapest available model (Haiku/gpt-4o-mini) instead of the primary model. Saves $0.10-0.50 per compaction.
- **Context Budget Allocator**: Formal token allocation across system prompt, tool defs, repo map, memory, workspace, pre-loaded files, and conversation. Adaptive: shrinks file budget as conversation grows. Triggers compaction at threshold.
- **LLM Reflection Engine**: Verbal self-reflection after failed attempts (Reflexion pattern). Asks "what failed, why, what to do differently" instead of mechanical summaries. Accumulates episodic memory buffer.
- **Self-Review Before Write**: Rubber duck debugging step between code generation and file write. Model explains its code and checks for bugs/regressions before applying.
- **Session Lifecycle (Self-Improvement Loop)**: Closed loop wiring OnSessionStart (retrieve guidelines + skills) and OnSessionEnd (learn guidelines, distill skills, record cost).
- **Import/Dependency Graph**: Parses import statements for Go, Python, TypeScript. Builds forward/reverse edges. DependenciesOf, DependentsOf, ImpactSet with BFS depth control.
- **Change-Set Aware Context**: Loads only code relevant to current `git diff`. 70-90% context reduction for focused tasks. FormatContext with token budgeting.
- **Landlock Sandbox (Linux)**: Zero-dependency, zero-overhead, unprivileged filesystem isolation. Restricts agent to project dir + /tmp. Default Linux sandbox.
- **seccomp-bpf Syscall Filtering (Linux)**: Blocks 21 dangerous syscalls (mount, ptrace, reboot, kexec_load, init_module, bpf, etc.). Applied via SysProcAttr.

### Changed
- `generateSummary()` now uses cheapest available model per provider instead of primary model
- Ecosystem roadmap added: `ECOSYSTEM-ROADMAP.md` with 30-feature prioritized implementation plan

## [hawk 0.1.0, untagged] — 2026-05-01

### Added
- **Bash Security**: zsh bypass protection, process substitution blocking, IFS injection detection, carriage return prevention, ANSI-C quoting detection, git commit safety
- **Hook System**: 8 event types with priority-based execution (pre_query, post_query, pre_tool, post_tool, session_start, session_end, permission_ask, error)
- **Plugin System**: manifest validation, install/list/uninstall, hook registration, command execution
- **Advanced Permissions**: auto-mode learning, command classifier, bypass killswitch, shadowed rule detection
- **Model Catalog**: 25+ models across 7 providers with pricing and context sizes
- **Session Memory**: extraction, search, and consolidation
- **Analytics**: event logging, session traces, cost tracking
- **Auth System**: secure token storage with OS keychain integration
- **Auto-Update**: GitHub release checking
- **LSP Integration**: JSON-RPC client and server manager
- **Voice Mode**: Whisper.cpp integration
- **Magic Docs**: Go AST parsing and automatic markdown generation
- **Worktree Tools**: EnterWorktree/ExitWorktree with validation
- **Retry Package**: exponential backoff for API resilience
- **Circuit Breaker**: three-state circuit breaker for fault tolerance
- **Rate Limiter**: token bucket algorithm
- **Logger**: structured logging with levels
- **Health Checks**: registry with status aggregation
- **Metrics**: counters, gauges, timers with atomic operations
- **Graceful Shutdown**: signal-based shutdown with hooks
- **Profiling**: CPU, memory, goroutine profiling
- **Tracing**: distributed tracing spans
- **Config Validation**: field-level validation errors
- **Benchmarks & Fuzz Tests**: bash security parsing
- **Shell Completion**: bash, zsh, fish, powershell
- **Docker**: multi-stage build with non-root user
- **Nix Flake**: reproducible builds
- **GitHub Actions**: CI with test, build, lint, coverage; release with GoReleaser

### Changed
- Improved error messages with context wrapping
- JSONL session storage with legacy JSON fallback
- Stream-JSON usage events with token tracking
- Pre-compiled regexes for performance

## [hawk 0.0.1, untagged] — 2026-04-30

### Added
- Project scaffold with cobra CLI and Bubbletea TUI
- Interactive chat REPL with textarea input, spinner, lipgloss styling
- relay wired as LLM provider dependency
- GitHub Actions CI
