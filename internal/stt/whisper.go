package stt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	defaultRecordSeconds = 10
	maxRecordSeconds     = 300
)

// WhisperCLITranscriber implements Transcriber over a local whisper / whisper-cli
// binary so offline voice input flows through the unified internal/stt pipeline.
type WhisperCLITranscriber struct {
	Binary string
	Model  string
}

var _ Transcriber = (*WhisperCLITranscriber)(nil)

// DetectWhisperCLI returns a WhisperCLITranscriber when a local whisper binary
// is available on PATH.
func DetectWhisperCLI() (*WhisperCLITranscriber, bool) {
	for _, bin := range []string{"whisper", "whisper-cli"} {
		if path, err := exec.LookPath(bin); err == nil && path != "" {
			return &WhisperCLITranscriber{Binary: bin, Model: "base"}, true
		}
	}
	return nil, false
}

// Name identifies the local whisper CLI backend.
func (w *WhisperCLITranscriber) Name() string {
	if strings.TrimSpace(w.Binary) == "" {
		return "whisper-cli"
	}
	return w.Binary
}

// Transcribe runs the configured local whisper binary against localPath into a
// private temporary output directory and returns the trimmed transcript text.
func (w *WhisperCLITranscriber) Transcribe(ctx context.Context, localPath, language string) (string, error) {
	bin := strings.TrimSpace(w.Binary)
	if bin == "" {
		bin = "whisper"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return "", fmt.Errorf("stt: local whisper binary %q not found on PATH: %w", bin, err)
	}
	model := strings.TrimSpace(w.Model)
	if model == "" {
		model = "base"
	}
	outDir, err := os.MkdirTemp("", "reflect-whisper-*")
	if err != nil {
		return "", fmt.Errorf("stt: create whisper temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(outDir) }()

	args := []string{"--model", model, "--output_format", "txt", "--output_dir", outDir}
	if lang := strings.TrimSpace(language); lang != "" {
		args = append(args, "--language", lang)
	}
	args = append(args, localPath)

	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- binary validated via LookPath, args are fixed internal flags
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("stt: %s failed: %w (%s)", bin, err, strings.TrimSpace(string(out)))
	}
	base := strings.TrimSuffix(filepath.Base(localPath), filepath.Ext(localPath))
	txtPath := filepath.Join(outDir, base+".txt")
	data, err := os.ReadFile(txtPath) // #nosec G304 -- txtPath is confined to freshly created outDir
	if err != nil {
		return "", fmt.Errorf("stt: read whisper transcript: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// AudioCaptureCommand resolves a cross-platform audio recording binary and argv
// writing WAV output to outFile for seconds duration.
func AudioCaptureCommand(goos string, seconds int, outFile string, lookPath func(string) (string, error)) (string, []string, error) {
	if seconds <= 0 {
		seconds = defaultRecordSeconds
	}
	if seconds > maxRecordSeconds {
		seconds = maxRecordSeconds
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	secStr := strconv.Itoa(seconds)

	if _, err := lookPath("sox"); err == nil {
		return "sox", []string{"-d", outFile, "trim", "0", secStr}, nil
	}
	if goos == "linux" {
		if _, err := lookPath("arecord"); err == nil {
			return "arecord", []string{"-f", "cd", "-d", secStr, "-t", "wav", outFile}, nil
		}
	}
	if _, err := lookPath("ffmpeg"); err == nil {
		switch goos {
		case "darwin":
			return "ffmpeg", []string{"-y", "-f", "avfoundation", "-i", ":0", "-t", secStr, outFile}, nil
		case "linux":
			return "ffmpeg", []string{"-y", "-f", "pulse", "-i", "default", "-t", secStr, outFile}, nil
		case "windows":
			return "ffmpeg", []string{"-y", "-f", "dshow", "-i", "audio=default", "-t", secStr, outFile}, nil
		}
	}
	return "", nil, fmt.Errorf("no supported audio recorder found on %s (install sox, arecord, or ffmpeg)", goos)
}

// TranscribeWithFallback transcribes localPath via the registered cloud/host
// Transcriber if configured, falling back to a detected local whisper CLI.
func TranscribeWithFallback(ctx context.Context, localPath, language string) (transcript, backend string, err error) {
	if Enabled() {
		text, err := Transcribe(ctx, localPath, language)
		return text, TranscriberName(), err
	}
	if local, ok := DetectWhisperCLI(); ok {
		text, err := local.Transcribe(ctx, localPath, language)
		return text, local.Name(), err
	}
	return "", "", fmt.Errorf("no speech-to-text backend configured (set REFLECT_STT=1 or install whisper)")
}

// RecordAndTranscribe captures audio into a private temporary WAV file using a
// cross-platform recorder and transcribes it through the unified STT pipeline.
func RecordAndTranscribe(ctx context.Context, seconds int, language string) (transcript, backend string, err error) {
	if !Enabled() {
		if _, ok := DetectWhisperCLI(); !ok {
			return "", "", fmt.Errorf("voice requires either configured STT (REFLECT_STT=1) or whisper on PATH")
		}
	}
	dir, err := os.MkdirTemp("", "reflect-voice-*")
	if err != nil {
		return "", "", fmt.Errorf("create voice temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	audioPath := filepath.Join(dir, "input.wav")
	bin, args, err := AudioCaptureCommand(runtime.GOOS, seconds, audioPath, exec.LookPath)
	if err != nil {
		return "", "", err
	}
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- bin and args come strictly from AudioCaptureCommand allowlist
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("audio recording failed (%s): %w (%s)", bin, err, strings.TrimSpace(string(out)))
	}
	return TranscribeWithFallback(ctx, audioPath, language)
}
