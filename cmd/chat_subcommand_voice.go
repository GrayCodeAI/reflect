package cmd

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/stt"
)

// voiceSubcommand implements the /voice slash command. It captures audio via a
// cross-platform recorder (sox, arecord, or ffmpeg) into a private temp file
// and transcribes it through the unified internal/stt pipeline (registered STT
// backend or local whisper CLI), then injects the transcript into the input box.
type voiceSubcommand struct{}

func (v *voiceSubcommand) Name() string        { return "voice" }
func (v *voiceSubcommand) Aliases() []string   { return nil }
func (v *voiceSubcommand) Description() string { return "record audio and transcribe to text input" }
func (v *voiceSubcommand) Usage() string       { return "[seconds]" }

// voiceResultMsg carries the outcome of the background recording/transcription
// back to the update loop so all model mutation stays on the Bubble Tea loop.
type voiceResultMsg struct {
	transcript string // non-empty: inject into the input and announce it
	info       string // non-empty: show as a system message
	err        string // non-empty: show as an error message
}

func (v *voiceSubcommand) Handle(m *chatModel, args []string, _ string) (tea.Model, tea.Cmd) {
	seconds := 10
	if len(args) > 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(args[0])); err == nil && n > 0 && n <= 300 {
			seconds = n
		}
	}
	backendLabel := stt.TranscriberName()
	if backendLabel == "" {
		if local, ok := stt.DetectWhisperCLI(); ok {
			backendLabel = local.Name()
		}
	}
	if backendLabel == "" {
		m.messages = append(m.messages, displayMsg{
			role:    "error",
			content: "Voice requires an STT backend (REFLECT_STT=1) or local whisper on PATH.",
		})
		return m, nil
	}
	m.messages = append(m.messages, displayMsg{
		role:    "system",
		content: fmt.Sprintf("Recording %ds audio via %s...", seconds, backendLabel),
	})
	return m, v.recordAndTranscribe(seconds)
}

func (v *voiceSubcommand) recordAndTranscribe(seconds int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+60)*time.Second)
		defer cancel()
		transcript, _, err := stt.RecordAndTranscribe(ctx, seconds, "")
		if err != nil {
			return voiceResultMsg{err: err.Error()}
		}
		if transcript == "" {
			return voiceResultMsg{info: "No speech detected in recording."}
		}
		return voiceResultMsg{transcript: transcript}
	}
}

func init() {
	subcommandRegistry.Register(&voiceSubcommand{})
}
