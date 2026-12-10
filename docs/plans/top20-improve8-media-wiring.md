# Top20 Improve8 — media/STT wiring: break the import cycle, ship the Relay facade

## Problem (verified on base `ce300c72`)

The Relay image/transcription wiring existed but was unreachable in every
build:

1. It lived in `internal/provider/gateway/media_backends.go` behind
   `//go:build media_engine`, a tag no release build (Makefile, GoReleaser,
   CI) sets. The `!media_engine` stub made `wireOptionalBackends` a no-op.
2. With the tag, the build cannot compile at all — import cycle
   `internal/tool → internal/config → internal/provider/gateway →
   internal/tool`:

   ```text
   $ go build -tags media_engine ./...
   package github.com/GrayCodeAI/reflect/cmd
       imports github.com/GrayCodeAI/reflect/internal/acp from acp.go
       imports github.com/GrayCodeAI/reflect/internal/engine from server.go
       imports github.com/GrayCodeAI/reflect/internal/automemory from stream.go
       imports github.com/GrayCodeAI/reflect/internal/config from store.go
       imports github.com/GrayCodeAI/reflect/internal/provider/gateway from catalog_api.go
       imports github.com/GrayCodeAI/reflect/internal/tool from media_backends.go
       imports github.com/GrayCodeAI/reflect/internal/config from bash.go: import cycle not allowed
   ```

   (`gateway` must not import `config`, and `tool` reaches `gateway` only
   through `config`; but the adapter in `gateway` imported `tool` and
   `stt` to install itself into their seams — a cycle by construction.)

3. The Relay side was never the blocker. The pinned `relay v1.0.0`
   (`go.mod`) already exposes the facade in `engine/media.go`:
   `(*Engine).GenerateImage` (line 36) and `(*Engine).Transcribe` (line 69),
   stateless per-call facades over OpenAI-compatible
   `POST /v1/images/generations` and `POST /v1/audio/transcriptions`
   (`provider/media` clients). Credentials/endpoint travel per call in
   `MediaOptions{APIKey, BaseURL}`; the engine stores no media state.

## Move rationale

The adapter (`routerMediaEngine`, `routerTranscriber`, `wireOptionalBackends`,
`mediaSize`) moved **verbatim** — same env gates (`REFLECT_MEDIA=1` /
`REFLECT_STT=1`), same credential vars (`REFLECT_MEDIA_API_KEY` /
`REFLECT_MEDIA_BASE_URL` / `REFLECT_MEDIA_MODEL`, `REFLECT_STT_*`), same
fail-safe defaults (seams stay `nil` unless a gate is `"1"`), same video
error — from `internal/provider/gateway/` to the composition root package
`cmd/` (`cmd/media_backends.go`, **no build tag**), where `gateway`, `tool`,
`stt`, and `config` are all already imported. The cycle is broken by
construction: nothing in `internal/` imports `cmd`, and `cmd` importing
`tool`/`stt`/`gateway` is ordinary downward composition.

One signature-level adjustment was required to keep the documented gateway
invariant ("all other Reflect packages hold a `*Gateway` … never an
`*relayengine.Engine`"):

- `gateway` gained concrete `(*Gateway).GenerateImage` /
  `(*Gateway).Transcribe` methods delegating to the engine facade, plus
  type aliases `MediaOptions`, `GenerateImageRequest`,
  `GenerateImageResult`, `TranscribeRequest`. They are deliberately **not**
  added to the `Provider` role interfaces, so existing `Provider` stubs are
  unaffected.
- The cmd adapter therefore holds a small local `relayMediaClient`
  interface with `gateway.*` types instead of `*relayengine.Engine`. The
  concrete engine satisfies the identical signatures (aliases), so tests
  build a real engine, wrap it with `gateway.NewFromEngine`, and exercise
  the production seam end-to-end.
- `MediaEngineBuildTagEnabled` moved to `cmd` and is now unconditionally
  `true`: wiring is always compiled in. The constant is retained only for
  compatibility with status surfaces written against the old name; passing
  `-tags media_engine` to the compiler is now a harmless no-op (verified:
  `go build -tags media_engine ./...` passes).

Deleted: `internal/provider/gateway/media_backends.go`,
`internal/provider/gateway/media_backends_stub.go`, and the
`wireOptionalBackends(eng)` call inside `gateway.New`.

## Wiring points (inspected, minimal seam chosen)

`gateway.New` has **no direct callers in `cmd/`, `internal/daemon/`, or
`sdk/`**. Production callers are:

| Caller | Path |
| --- | --- |
| `internal/engine.BuildChatClient` / `BuildChatClientForSettings` | reached from `cmd` via `NewReflectSession*` (TUI, exec, mission, multiagent worker) |
| `internal/config.newRelayEngine` / `NewRelayEngineForSettings` / `codingPreflight` | settings/catalog/preflight lookups, reached from `cmd` |
| `gateway.defaultGateway`, `gateway.PreflightWithProviders` | internal stateless lookups |

`sdk/` is a network client for the daemon (no gateway construction), and
the daemon server is started only from `cmd/daemon.go:runDaemonStart`.

Because every shipped path funnels through the cobra tree, the single
correct wiring point is the root command's `PersistentPreRunE` in
`cmd/root.go`, which runs before any subcommand builds sessions/tools and
is inherited by all subcommands including `daemon start`. It calls
`wireOptionalMediaBackends()` (in `cmd/media_backends.go`), which:

- returns immediately when both gates are off — no engine construction,
  seams stay `nil`, default behavior byte-identical;
- otherwise builds one gateway via `gateway.New` (so the reflect
  credential-store identity is declared exactly as on every other
  construction path) and calls `wireOptionalBackends(gw)`;
- on construction failure, logs a warning and leaves the seams unwired
  (fail-safe). Doctor then names the gate/credential prerequisites.

Programmatic embedders of `internal/engine` (outside the shipped binary)
are intentionally not covered: they cannot import `cmd` (that would
recreate an upward dependency), and the `tool.SetMediaEngine` /
`stt.SetTranscriber` seams remain the documented host hook for them.

## Doctor / honesty text changes

Wiring is compiled into every binary, so a build tag is never the missing
prerequisite anymore. Missing prerequisites are now env-gated throughout:

- `cmd/backend_status.go` (`mediaMissingPrerequisites`): gate off →
  `env REFLECT_MEDIA=1 not set (Relay facade wiring is compiled into this
  binary; set REFLECT_MEDIA_API_KEY, REFLECT_MEDIA_BASE_URL,
  REFLECT_MEDIA_MODEL for the upstream endpoint)` (STT analogue);
  gate on but unwired → names the credential vars and the fail-safe skip.
- `internal/tool/backend_status.go` (`mediaBackendMissing`, shared by the
  `GenerateMedia` error, its tool description, and `MediaBackendStatus()`):
  now names `REFLECT_MEDIA=1` plus the three `REFLECT_MEDIA_*` credential
  vars instead of `-tags media_engine`.
- `internal/stt.Transcribe` error: now names `REFLECT_STT=1` plus the three
  `REFLECT_STT_*` credential vars instead of `-tags media_engine`.
- README media/voice rows updated to match.

Tests were updated to assert the new text and explicitly assert the absence
of `media_engine` in doctor/tool/STT prerequisite strings
(`cmd/backend_status_test.go`, `internal/tool/backend_status_test.go`,
`cmd/media_backends_test.go`).

## Video

Unchanged honesty: relay v1.0.0 `engine/media.go` exposes only
`GenerateImage` and `Transcribe` (no `Video` hits in the file), so
`routerMediaEngine.GenerateVideo` keeps returning
`video generation via the relay backend is not wired; no video backend installed`.

## ComputerUse verdict

**No Relay facade for desktop control exists in v1.0.0 — evidence:**

```text
$ grep -rn Computer .../relay@v1.0.0/engine/          → (no hits)
$ grep -rn Computer .../relay@v1.0.0 --include='*.go' → (no hits)
```

So the `tool.SetComputerBackend` seam and its honesty text
(`computerBackendMissing`, doctor's computer-use row, hidden-from-catalog
while unwired) are left exactly as-is, per task. A future Relay desktop
facade would slot into `cmd/` the same way media did.

## Verification

- `go build ./...` — pass
- `go build -tags media_engine ./...` — pass (tag is a no-op)
- New `cmd/media_backends_test.go`: real Relay engine (concrete
  `*relayengine.Engine` via `gateway.NewFromEngine`) against an
  `httptest` OpenAI-compatible upstream (`/v1/images/generations`,
  `/v1/audio/transcriptions`) — adapter image path asserts model/size
  (`16:9 → 1792x1024`) / `Authorization` on the wire and decoded bytes back;
  transcription path asserts multipart model + filename and transcript
  text; video/editing stay honest; gate-off leaves both seams `nil`;
  gate-on wires both seams and round-trips through `stt.Transcribe` and
  the `GenerateMedia` tool (file persisted); nil-gateway media calls
  fail safe.
- `go test ./cmd/ ./internal/tool/ ./internal/provider/... ./internal/stt/`
  — pass; `make boundaries` — pass; `gofmt` clean.
