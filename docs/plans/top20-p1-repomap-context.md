# P1-8: Repomap consolidation + @-mentions + ACI shaping

Status: Implemented (branch `feat/repomap-context`; verified with `go build ./...`, targeted package tests including the full `cmd` suite, and `gofmt` clean)
Source: Aider repomap (graph-ranked symbols under a `--map-tokens` budget, explicit chat files, multi-root), SWE-agent ACI (windowed viewer, filename-first search, explicit empty-output message), Continue-style `@`-mentions. Concepts only; no code copied. Report G29/G30/G31 (`reports/Top harness features for Reflect.md`, P1-8).

## Existing

- Two repomap implementations:
  - `internal/context/repomap` — prompt-injection shim: Go AST + regex extractors, file-level PageRank over the import graph, git-churn multiplier, token-budgeted `Render`. Used by the `--repo-map` flag path in `cmd/options.go:191`.
  - `internal/intelligence/repomap` — deep analysis engine (call graphs, BM25, pagerank over symbols, quality signals, API scanning, watcher). Its `Generate` scans alphabetically, extracts symbols with broader language parsers, and `Format` truncates by a token estimate. Used by the settings-toggle prompt path in `cmd/options.go:206`, by `--watch` (`cmd/chat.go:485`), hierarchy building (`cmd/autoinit.go:68`), and gitignore loading (`cmd/context_export.go:271`).
- `@`-mentions: `internal/mention.ParseMentions` extracts bare/quoted `@path` tokens; `cmd/mentions.go:handleMentions` (called from `cmd/chat_submit.go:98`) reads each file (50,000-char cap, sensitive-path block) and appends it as system context. No `@symbol`, `@diff`, or `@url` kinds.
- Tool output shaping: `Read` returns whole files unbounded by lines (10 MiB byte cap only) or raw ranges; `Grep` results are flat `path:line: text` lines in walk order; an empty successful Bash result is the empty string. No windowed viewer, filename-first grouping, or explicit no-output message.

## Decision

Adopt-host (G29+G30+G31), grep/LSP/AST only — no embeddings or vector index (G31: the field is retreating from embeddings; `grep` + AST extraction is the local index).

1. **Canonical repomap = `internal/context/repomap`.** It is already the token-budgeted, PageRank-ranked prompt path and is stdlib-only. Extend it with:
   - symbol-level ranking (definition/reference counts over other files' contents, applied within each file's block),
   - symbol line numbers (Go AST positions, regex match offsets),
   - multi-root builds (`RepoMapRoots`/`BuildRoots`; paths prefixed with the root label when more than one root is given),
   - explicit chat files (`Options.ChatFiles` / `PinFiles`) rendered first regardless of rank,
   - non-Go import resolution by directory/module-stem matching (previously Go-only), so Python/JS fixtures rank too.
2. **Deprecate `intelligence.Generate`/`Format` for prompt maps** (public API kept one step): mark them `Deprecated`, order `Generate` results by the canonical graph rank, add `GenerateRoots(roots, chatFiles, opts)` delegating per-root to `Generate` with canonical ordering and chat-file pinning, and switch `cmd/options.go` so both the flag and settings prompt paths use the canonical `ctxrepomap.RepoMap`. The deep engine's other analyses (symbol graph, hierarchy, watcher, search) stay in `internal/intelligence/repomap`; they are not prompt-map entry points.
3. **Composer `@`-mentions** in `cmd/mentions.go` (+ parser in `internal/mention/typed.go`):
   - `@file:path[:start-end]` and legacy bare `@path` / `@"quoted path"`,
   - `@symbol:Name` — definitions found via the canonical repomap graph, expanded as a bounded windowed snippet at the definition,
   - `@diff[:base]` — `git diff` (working tree, or against `base`) via a stubbable runner,
   - `@url:https://…` — via the existing `WebFetch` tool (`ValidateURLPublic` SSRF guard + `SSRFSafeClient` inside the tool),
   - every expansion is byte- and line-capped, sensitive paths are refused, missing files/symbols produce an error notice instead of silent drops.
4. **ACI shaping** in `internal/tool` (`aci.go`): 100-line windowed `Read` output with `file:start-end` header and continuation footer, filename-first grouped `Grep` results, and `succeeded, no output` for empty successful Bash results and empty reads/searches. Shaping is lossless or explicitly windowed (full content remains on disk and in session records; the footer names the exact offset/limit needed to fetch the rest).

## Verification

- Repomap golden ranking tests on Go and Python fixture repos; token-budget tests; multi-root and chat-files pinning tests.
- `@`-mention expansion tests for all four kinds, caps, and missing file/symbol.
- ACI shaping unit tests (window, grouping, empty output).
- `go build ./...`, targeted package tests, `gofmt` clean.
