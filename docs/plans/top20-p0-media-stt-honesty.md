# P0-3: Media/STT/ComputerUse/CodeMatch honesty + image caps

Status: Implemented (Dec 2026, tests verified — see Verification)
Source: report `reports/Top harness features for Reflect.md` §P0-3, D1, G36/G47; audit
`research_notes/Top harness features for Reflect/reflect_audit.md` §1, §9, §10 (Gap-05)

## Existing

- Gap-05's ✅ overstated a release binary: GenerateMedia's engine is a nil package var
  (`internal/tool/media_generation.go`), wired only under the `media_engine` build tag +
  `REFLECT_MEDIA=1` (`internal/provider/gateway/media_backends.go`), a tag no
  Makefile/GoReleaser target sets; the default stub is a no-op. Video returns "not wired"
  even in that build. STT follows the same tag/env path (`REFLECT_STT=1`), while TUI
  `/voice` bypasses it and shells out to `whisper`/`sox`/`ffmpeg`.
- ComputerUse has **no production caller** of `tool.SetComputerBackend` anywhere; the tool
  always failed closed (`internal/tool/computer_use.go:64-94`).
- CodeMatch always errors in shipped builds: `internal/tool/code_match_nocgo.go` under
  `CGO_ENABLED=0`, while README presented it as working. All official builds are
  `CGO_ENABLED=0` (Makefile/GoReleaser).
- `reflect doctor` had a terse `Backends (Gap-05)` block (media/stt/computer, no CodeMatch,
  no named prerequisite) and the JSON doctor had no backend section at all.
- TUI image-cap bypass: `cmd/image.go` `ReadImageFile` read whole files checking only the
  extension, while `internal/attachment` enforced 10MiB/file, 4 images/message, 20MiB
  combined, 16Mpx (`attachment.DefaultLimits()`).

## Decision

Relay-owned engines (G47); Adopt-host honesty only. **No real media/STT engine is wired in
this change** — the published Relay facade path (`-tags media_engine`) is not reachable
from a release build (and currently does not compile: `gateway → tool → config → gateway`
import cycle under the tag; pre-existing, out of scope here). Reflect reports the seams
honestly and fails closed, per Gap-05's own decision ("unwired default error text
unchanged" in intent, now with the prerequisite named).

Gating choice — **registration-time gating via the existing `available` hook**, the same
mechanism PowerShell already uses (`nativeToolPlugin.available` in
`cmd/harness_tool_plugins.go`, consulted by `enabled()`/`selectedNativeTools`/
`registryForWorkspace`):

- `GenerateMedia` is catalog-visible only when `tool.MediaBackendAvailable()`;
- `ComputerUse` only when `tool.ComputerBackendAvailable()`;
- `CodeMatch` only when `tool.CodeMatchAvailable()` (cgo builds).

Why not descriptions alone: the lazy surface still surfaces these tools via ToolSearch
matching name/aliases/description, so description-only honesty still offered a broken tool
to the model. Why not delete the tools: hosts that wire a backend (tests, SDK embedding,
future Relay facade) get the tool back automatically at next registry construction, and
direct `Execute` still fails closed naming the prerequisite. `allTools()` remains the
unconditional inventory for capability-policy checks.

## Scope delivered

1. **Doctor backend status** (`cmd/backend_status.go`, shared by doctor text, `doctorOutput`,
   and `doctorJSON`'s `backends` array): one row each for media generation,
   STT/transcription, computer use, and code match — wired (with backend name) or unwired
   with the exact missing prerequisite: `media_engine` build tag
   (`gateway.MediaEngineBuildTagEnabled`), `REFLECT_MEDIA`/`REFLECT_STT` env gates, Relay
   facade wiring, `SetComputerBackend` host wiring, CGO for CodeMatch, and the external
   `whisper`/`sox`/`ffmpeg` binaries for TUI `/voice`. No credential values are read.
2. **Honest tool errors/descriptions** (`internal/tool/backend_status.go`): shared
   missing-prerequisite strings feed the fail-closed errors
   (`backend not configured: …`), the `Description()` of all three tools (unavailable
   wording when unwired), and `BackendStatus` helpers. STT's nil-transcriber error and
   `stt.TranscriberName()` updated likewise. Gateway exports
   `MediaEngineBuildTagEnabled`, `EnvMediaGate`, `EnvSTTGate` (both build variants).
3. **Registration gating** as above (`cmd/harness_tool_plugins.go`).
4. **Image caps** (`cmd/image.go`): `ReadImageFile`/`ReadImageFiles` enforce
   `attachment.DefaultLimits()` — per-file bytes (stat + bounded read), per-message count
   and combined bytes (`validateImageBatchSizes`), and 16Mpx via `image.DecodeConfig`
   (bmp decoder registered for `.bmp`). Undecodable headers are rejected instead of being
   forwarded unchecked. Current TUI callers attach one image per turn, which the
   per-message caps satisfy; `ReadImageFiles` keeps them enforced for multi-image paste.
   No cap numbers are duplicated — all limits come from `DefaultLimits()`.
5. **README sweep** (only the CodeMatch/media/voice/ComputerUse rows): each now states
   its release-build unavailability and prerequisite instead of presenting a working tool.

## Verification

- `CGO_ENABLED=0 go build ./...` — pass.
- `CGO_ENABLED=0 go test ./internal/tool/ -run 'TestComputer|TestMedia|TestCodeMatch|TestGenerateMedia' -count=1` — pass
  (includes new `TestMediaBackendNotConfigured`, `TestComputerBackendNotConfigured`,
  `TestCodeMatchBackendNotConfiguredWithoutCGO`).
- `CGO_ENABLED=0 go test ./cmd/ -run 'TestDoctor|TestReadImage|TestValidateImage|TestUnwiredTools' -count=1` — pass
  (doctor prerequisite/wired reporting across text+JSON, catalog gating, oversize and
  over-pixel image rejection, batch count/combined caps).
- `CGO_ENABLED=0 go test ./internal/tool/ ./internal/stt/... ./internal/attachment/... ./internal/provider/gateway/ ./cmd/ -count=1` — pass.
- `CGO_ENABLED=1 go vet ./internal/tool/` + CodeMatch tests — pass (cgo path unchanged).
- `gofmt`/`gofumpt` clean on touched files; manual `reflect doctor` (text and `--json`)
  in a `CGO_ENABLED=0` build shows all four backends unwired with prerequisites.
- `make boundaries` — pass.

## Out of scope / blockers

- Wiring a real media/STT engine: needs the Relay facade published and reachable from a
  release build (filed in Relay first, per AGENTS.md provider ownership); the current
  `-tags media_engine` build fails with a pre-existing import cycle
  (`gateway → tool → config → gateway`), intentionally not fixed here.
- Video generation and a production ComputerUse backend remain unwired by design; doctor
  and tool descriptions say so.
- `ReadImageBytes` (raw-bytes helper, no production caller) keeps its no-error signature;
  file-backed admission goes through the capped `ReadImageFile(s)`.
