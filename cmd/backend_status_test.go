package cmd

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/stt"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

type doctorMockMediaEngine struct{}

func (doctorMockMediaEngine) Name() string { return "doctor-mock-media" }
func (doctorMockMediaEngine) GenerateImage(_ context.Context, _, _ string, _ tool.MediaOptions) ([]tool.MediaResult, error) {
	return nil, nil
}

func (doctorMockMediaEngine) GenerateVideo(_ context.Context, _, _ string, _ tool.MediaOptions) ([]tool.MediaResult, error) {
	return nil, nil
}

type doctorMockComputer struct{}

func (doctorMockComputer) Name() string                                 { return "doctor-mock-computer" }
func (doctorMockComputer) Snapshot(_ context.Context) (string, error)   { return "", nil }
func (doctorMockComputer) Click(_ context.Context, _ string) error      { return nil }
func (doctorMockComputer) Type(_ context.Context, _ string) error       { return nil }
func (doctorMockComputer) Scroll(_ context.Context, _, _ string) error  { return nil }
func (doctorMockComputer) Press(_ context.Context, _ string) error      { return nil }
func (doctorMockComputer) Screenshot(_ context.Context) (string, error) { return "", nil }

type doctorMockTranscriber struct{}

func (doctorMockTranscriber) Name() string { return "doctor-mock-stt" }
func (doctorMockTranscriber) Transcribe(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

// clearPluggableBackends pins every seam to unwired for the duration of a
// test and restores the previous state afterwards.
func clearPluggableBackends(t *testing.T) {
	t.Helper()
	tool.SetMediaEngine(nil)
	tool.SetComputerBackend(nil)
	stt.SetTranscriber(nil)
	t.Cleanup(func() {
		tool.SetMediaEngine(nil)
		tool.SetComputerBackend(nil)
		stt.SetTranscriber(nil)
	})
}

func findBackendStatus(t *testing.T, entries []backendStatusEntry, name string) backendStatusEntry {
	t.Helper()
	for _, entry := range entries {
		if strings.Contains(strings.ToLower(entry.Name), name) {
			return entry
		}
	}
	t.Fatalf("no backend status entry containing %q in %+v", name, entries)
	return backendStatusEntry{}
}

func TestDoctorBackendStatusReportsMissingPrerequisites(t *testing.T) {
	clearPluggableBackends(t)
	t.Setenv("REFLECT_MEDIA", "")
	t.Setenv("REFLECT_STT", "")

	entries := backendStatuses()
	if len(entries) != 4 {
		t.Fatalf("backendStatuses = %d entries, want 4 (media, stt, computer, code match): %+v", len(entries), entries)
	}

	media := findBackendStatus(t, entries, "media")
	if media.Wired || media.Status != "unwired" || !strings.Contains(media.Missing, "REFLECT_MEDIA") || !strings.Contains(media.Missing, "REFLECT_MEDIA_API_KEY") || strings.Contains(media.Missing, "media_engine") {
		t.Fatalf("media status = %+v, want unwired naming REFLECT_MEDIA + credential env vars, with no build-tag prerequisite", media)
	}

	sttEntry := findBackendStatus(t, entries, "stt")
	if sttEntry.Wired || sttEntry.Status != "unwired" || !strings.Contains(sttEntry.Missing, "REFLECT_STT") || !strings.Contains(sttEntry.Missing, "REFLECT_STT_API_KEY") || strings.Contains(sttEntry.Missing, "media_engine") || !strings.Contains(sttEntry.Missing, "whisper") {
		t.Fatalf("stt status = %+v, want unwired naming REFLECT_STT + credential env vars (no build tag) + /voice whisper prerequisite", sttEntry)
	}

	computer := findBackendStatus(t, entries, "computer")
	if computer.Wired || computer.Status != "unwired" || !strings.Contains(computer.Missing, "SetComputerBackend") {
		t.Fatalf("computer status = %+v, want unwired naming SetComputerBackend", computer)
	}

	codeMatch := findBackendStatus(t, entries, "code match")
	if tool.CodeMatchAvailable() {
		if !codeMatch.Wired {
			t.Fatalf("code match status = %+v, want wired in a cgo build", codeMatch)
		}
	} else if codeMatch.Wired || !strings.Contains(codeMatch.Missing, "CGO") || !strings.Contains(codeMatch.Missing, "CGO_ENABLED=0") {
		t.Fatalf("code match status = %+v, want unwired naming CGO/CGO_ENABLED=0", codeMatch)
	}

	// The section must reach every doctor surface, not just the helper.
	settings := reflectconfig.Settings{}
	for name, out := range map[string]string{
		"doctorReport": doctorReport(settings),
		"doctorOutput": doctorOutput(settings),
	} {
		for _, want := range []string{"Backend status:", "media generation", "stt/transcription", "computer use", "code match", "unwired"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s missing %q\nOutput:\n%s", name, want, out)
			}
		}
	}

	var decoded struct {
		Backends []backendStatusEntry `json:"backends"`
	}
	if err := json.Unmarshal([]byte(doctorJSON(settings)), &decoded); err != nil {
		t.Fatalf("doctorJSON: %v", err)
	}
	if len(decoded.Backends) != 4 {
		t.Fatalf("doctorJSON backends = %d entries, want 4: %+v", len(decoded.Backends), decoded.Backends)
	}
	if jsonMedia := findBackendStatus(t, decoded.Backends, "media"); jsonMedia.Wired || !strings.Contains(jsonMedia.Missing, "REFLECT_MEDIA") {
		t.Fatalf("doctorJSON media status = %+v, want unwired naming REFLECT_MEDIA", jsonMedia)
	}
}

func TestDoctorBackendStatusReportsWiredBackends(t *testing.T) {
	clearPluggableBackends(t)
	tool.SetMediaEngine(doctorMockMediaEngine{})
	tool.SetComputerBackend(doctorMockComputer{})
	stt.SetTranscriber(doctorMockTranscriber{})

	entries := backendStatuses()
	if media := findBackendStatus(t, entries, "media"); !media.Wired || !strings.Contains(media.Detail, "doctor-mock-media") || !strings.Contains(media.Detail, "video") {
		t.Fatalf("wired media status = %+v, want wired naming the engine and the video caveat", media)
	}
	if entry := findBackendStatus(t, entries, "stt"); !entry.Wired || !strings.Contains(entry.Detail, "doctor-mock-stt") {
		t.Fatalf("wired stt status = %+v, want wired naming the transcriber", entry)
	}
	if entry := findBackendStatus(t, entries, "computer"); !entry.Wired || !strings.Contains(entry.Detail, "doctor-mock-computer") {
		t.Fatalf("wired computer status = %+v, want wired naming the backend", entry)
	}
}

func TestUnwiredToolsHiddenFromDefaultCatalog(t *testing.T) {
	clearPluggableBackends(t)
	plan := toolPlanForTest(t)

	eager, lazy := selectedNativeTools(plan)
	tools := append(append([]tool.Tool{}, eager...), lazy...)
	for _, name := range []string{"GenerateMedia", "ComputerUse"} {
		if findToolBySpec(tools, name) != nil {
			t.Fatalf("%s must be hidden from the default catalog while its backend is unwired", name)
		}
	}
	if !tool.CodeMatchAvailable() && findToolBySpec(tools, "CodeMatch") != nil {
		t.Fatal("CodeMatch must be hidden from the default catalog in a CGO_ENABLED=0 build")
	}

	// Wiring a backend re-admits its tool without any other config change.
	tool.SetMediaEngine(doctorMockMediaEngine{})
	tool.SetComputerBackend(doctorMockComputer{})
	eager, lazy = selectedNativeTools(plan)
	tools = append(append([]tool.Tool{}, eager...), lazy...)
	for _, name := range []string{"GenerateMedia", "ComputerUse"} {
		if findToolBySpec(tools, name) == nil {
			t.Fatalf("%s must appear in the catalog once its backend is wired", name)
		}
	}
}
