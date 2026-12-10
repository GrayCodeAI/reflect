package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/stt"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// backendStatusEntry is one row of the doctor "Backend status" section
// (P0-3). Every pluggable backend whose release build may be unwired gets a
// row naming its wired state and, when unwired, the exact missing
// prerequisite — build tag, env gate, Relay facade wiring, host backend, or
// cgo — so a release-binary user is never told a tool works when it cannot
// (report D1/G47, audit §1/§10).
type backendStatusEntry struct {
	Name    string `json:"name"`
	Wired   bool   `json:"wired"`
	Status  string `json:"status"`
	Missing string `json:"missing,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

func backendStatuses() []backendStatusEntry {
	return []backendStatusEntry{
		mediaBackendStatusEntry(),
		sttBackendStatusEntry(),
		computerBackendStatusEntry(),
		codeMatchBackendStatusEntry(),
	}
}

// formatBackendStatuses renders backendStatuses as the doctor text section.
func formatBackendStatuses() string {
	var b strings.Builder
	b.WriteString("Backend status:\n")
	for _, entry := range backendStatuses() {
		line := "  " + entry.Name + ": " + entry.Status
		if entry.Missing != "" {
			line += " — missing: " + entry.Missing
		}
		if entry.Detail != "" {
			if entry.Missing != "" {
				line += "; " + entry.Detail
			} else {
				line += " (" + entry.Detail + ")"
			}
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func mediaBackendStatusEntry() backendStatusEntry {
	entry := backendStatusEntry{Name: "media generation (GenerateMedia)"}
	if tool.MediaBackendAvailable() {
		entry.Wired = true
		entry.Status = "wired"
		entry.Detail = "engine: " + nameOr(tool.MediaEngineName(), "installed") + "; video generation is not wired via the Relay backend"
		return entry
	}
	entry.Status = "unwired"
	entry.Missing = mediaMissingPrerequisites(gateway.EnvMediaGate)
	return entry
}

func sttBackendStatusEntry() backendStatusEntry {
	entry := backendStatusEntry{Name: "stt/transcription (voice notes)"}
	voice := voiceBinaryStatus()
	if stt.Enabled() {
		entry.Wired = true
		entry.Status = "wired"
		entry.Detail = "transcriber: " + nameOr(stt.TranscriberName(), "installed") + "; " + voice
		return entry
	}
	entry.Status = "unwired"
	entry.Missing = mediaMissingPrerequisites(gateway.EnvSTTGate) + "; " + voice + " (external binaries for the TUI /voice path)"
	return entry
}

func computerBackendStatusEntry() backendStatusEntry {
	entry := backendStatusEntry{Name: "computer use (ComputerUse)"}
	if tool.ComputerBackendAvailable() {
		entry.Wired = true
		entry.Status = "wired"
		entry.Detail = "backend: " + nameOr(tool.ComputerBackendName(), "installed")
		return entry
	}
	entry.Status = "unwired"
	entry.Missing = "no production backend wired (tool.SetComputerBackend has no production caller in this binary); a host must wire a native desktop backend"
	return entry
}

func codeMatchBackendStatusEntry() backendStatusEntry {
	entry := backendStatusEntry{Name: "code match (CodeMatch)"}
	if tool.CodeMatchAvailable() {
		entry.Wired = true
		entry.Status = "wired"
		entry.Detail = "available in this build (cgo: tree-sitter go/python/typescript/tsx grammars; CGO_ENABLED=0: Go only via go/ast)"
		return entry
	}
	entry.Status = "unwired"
	entry.Missing = "CGO: tree-sitter grammars require a cgo build (this binary was built with CGO_ENABLED=0, like all release builds)"
	return entry
}

// mediaMissingPrerequisites names why the media_engine-gated wiring (media
// or STT, selected by envGate) installed no backend in this binary.
func mediaMissingPrerequisites(envGate string) string {
	var missing []string
	if !gateway.MediaEngineBuildTagEnabled {
		missing = append(missing, "build tag media_engine not set in this binary (Relay facade wiring is compiled out; release builds do not set it)")
	}
	if os.Getenv(envGate) != "1" {
		missing = append(missing, fmt.Sprintf("env %s=1 not set", envGate))
	}
	if len(missing) == 0 {
		// Tag set and gate open, yet no backend installed: the published
		// Relay facade wiring did not provide one (video is never wired).
		missing = append(missing, "published Relay facade wiring did not install a backend")
	}
	return strings.Join(missing, "; ")
}

// voiceBinaryStatus reports the external binaries the TUI /voice path shells
// out to (chat_subcommand_voice.go). This path bypasses the stt package, so
// doctor must surface it separately from the Relay STT wiring above.
func voiceBinaryStatus() string {
	whisper := "whisper missing"
	if _, err := exec.LookPath("whisper"); err == nil {
		whisper = "whisper found"
	}
	recorder := "no recorder (sox/ffmpeg) found"
	if _, err := exec.LookPath("sox"); err == nil {
		recorder = "sox found"
	} else if _, err := exec.LookPath("ffmpeg"); err == nil {
		recorder = "ffmpeg found"
	}
	return fmt.Sprintf("TUI /voice: %s, %s", whisper, recorder)
}

func nameOr(name, fallback string) string {
	if strings.TrimSpace(name) == "" {
		return fallback
	}
	return name
}
