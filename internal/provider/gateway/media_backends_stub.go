//go:build !media_engine

package gateway

import relayengine "github.com/GrayCodeAI/relay/engine"

// MediaEngineBuildTagEnabled reports whether this binary was compiled with
// the media_engine build tag. Release builds (Makefile/GoReleaser) do not
// set it, so the Relay facade wiring in media_backends.go is compiled out
// and wireOptionalBackends is a no-op. Status surfaces (`reflect doctor`)
// report this constant so an unwired backend names its missing prerequisite
// instead of implying REFLECT_MEDIA=1 alone would enable it in a release
// binary.
const MediaEngineBuildTagEnabled = false

// Env gates for opt-in backend wiring. They only take effect in a
// media_engine build; the names are exported so doctor/status reporting can
// name the exact prerequisite without duplicating the literals.
const (
	EnvMediaGate = "REFLECT_MEDIA"
	EnvSTTGate   = "REFLECT_STT"
)

// wireOptionalBackends is a no-op when the media_engine build tag is disabled.
// The full implementation (media_backends.go) is only compiled with
// -tags media_engine and requires a Relay engine facade exposing the
// GenerateImage/Transcribe methods; no release build sets that tag.
func wireOptionalBackends(eng *relayengine.Engine) {}
