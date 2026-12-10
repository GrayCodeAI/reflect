package tool

import "fmt"

// Missing-prerequisite text shared by the fail-closed Execute errors, the
// tool descriptions, and (via BackendStatus) any host status surface such as
// `reflect doctor`. Keeping one string per backend prevents the error, the
// model-facing description, and the doctor report from drifting apart — the
// D1 honesty failure this file exists to prevent:
//
//   - GenerateMedia: no engine is installed unless the host wires one. The
//     release binary's cmd composition root wires the Relay facade when
//     REFLECT_MEDIA=1 (plus REFLECT_MEDIA_API_KEY / REFLECT_MEDIA_BASE_URL /
//     REFLECT_MEDIA_MODEL); video generation is not wired at all.
//   - ComputerUse: no production caller wires a backend in release builds.
//   - CodeMatch: full tree-sitter grammars need cgo. Release builds are
//     CGO_ENABLED=0 and provide Go-only structural search via go/ast
//     (see code_match_nocgo.go); python/typescript/tsx queries there return
//     the requires-cgo error below instead of pretending to search.
const (
	mediaBackendMissing    = "requires a host-wired media engine (tool.SetMediaEngine); the Relay facade wiring compiled into this binary needs REFLECT_MEDIA=1 plus REFLECT_MEDIA_API_KEY / REFLECT_MEDIA_BASE_URL / REFLECT_MEDIA_MODEL for the image endpoint (video generation is not wired)"
	computerBackendMissing = "requires a host-wired computer backend (tool.SetComputerBackend); no production backend is wired in release builds"
	codeMatchMissing       = "CodeMatch requires a cgo build for python/typescript/tsx tree-sitter grammars (linked at compile time; release builds use CGO_ENABLED=0, where Go structural search via go/ast is available but other languages are not)"
)

// BackendStatus reports whether one pluggable tool backend is wired and,
// when it is not, which prerequisite is missing.
type BackendStatus struct {
	Name   string `json:"name"`
	Wired  bool   `json:"wired"`
	Detail string `json:"detail"`
}

// MediaBackendAvailable reports whether a media engine is installed.
func MediaBackendAvailable() bool { return mediaEngine != nil }

// ComputerBackendAvailable reports whether a computer-use backend is installed.
func ComputerBackendAvailable() bool { return computerBackend != nil }

// MediaBackendStatus reports GenerateMedia's wiring state.
func MediaBackendStatus() BackendStatus {
	if mediaEngine != nil {
		name := mediaEngine.Name()
		if name == "" {
			name = "installed"
		}
		return BackendStatus{Name: "media generation", Wired: true, Detail: fmt.Sprintf("wired (%s); video generation is not wired via the Relay backend", name)}
	}
	return BackendStatus{Name: "media generation", Wired: false, Detail: "unwired — missing: " + mediaBackendMissing}
}

// ComputerBackendStatus reports ComputerUse's wiring state.
func ComputerBackendStatus() BackendStatus {
	if computerBackend != nil {
		name := computerBackend.Name()
		if name == "" {
			name = "installed"
		}
		return BackendStatus{Name: "computer use", Wired: true, Detail: fmt.Sprintf("wired (%s)", name)}
	}
	return BackendStatus{Name: "computer use", Wired: false, Detail: "unwired — missing: " + computerBackendMissing}
}

// CodeMatchBackendStatus reports CodeMatch's availability in this build.
func CodeMatchBackendStatus() BackendStatus {
	if CodeMatchAvailable() {
		return BackendStatus{Name: "code match", Wired: true, Detail: "available in this build (tree-sitter grammars in cgo builds; Go only via go/ast in pure-Go CGO_ENABLED=0 builds)"}
	}
	return BackendStatus{Name: "code match", Wired: false, Detail: "unwired — missing: " + codeMatchMissing}
}

// mediaBackendNotConfigured is the fail-closed GenerateMedia error.
func mediaBackendNotConfigured() error {
	return fmt.Errorf("backend not configured: no media engine installed — %s", mediaBackendMissing)
}

// computerBackendNotConfigured is the fail-closed ComputerUse error.
func computerBackendNotConfigured() error {
	return fmt.Errorf("backend not configured: no computer backend installed — %s", computerBackendMissing)
}
