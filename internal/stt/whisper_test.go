package stt

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type stubVoiceTranscriber struct {
	name string
	text string
	err  error
}

func (s *stubVoiceTranscriber) Name() string { return s.name }
func (s *stubVoiceTranscriber) Transcribe(_ context.Context, _, _ string) (string, error) {
	return s.text, s.err
}

func TestAudioCaptureCommandCrossPlatform(t *testing.T) {
	only := func(allowed ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			if slices.Contains(allowed, name) {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}

	bin, args, err := AudioCaptureCommand("linux", 12, "/tmp/in.wav", only("arecord"))
	if err != nil || bin != "arecord" || !slices.Contains(args, "12") {
		t.Fatalf("linux arecord: bin=%q args=%v err=%v", bin, args, err)
	}

	bin, args, err = AudioCaptureCommand("linux", 10, "/tmp/in.wav", only("ffmpeg"))
	if err != nil || bin != "ffmpeg" || !slices.Contains(args, "pulse") {
		t.Fatalf("linux ffmpeg: bin=%q args=%v err=%v", bin, args, err)
	}

	bin, args, err = AudioCaptureCommand("darwin", 10, "/tmp/in.wav", only("ffmpeg"))
	if err != nil || bin != "ffmpeg" || !slices.Contains(args, "avfoundation") {
		t.Fatalf("darwin ffmpeg: bin=%q args=%v err=%v", bin, args, err)
	}

	bin, args, err = AudioCaptureCommand("windows", 10, "C:\\in.wav", only("ffmpeg"))
	if err != nil || bin != "ffmpeg" || !slices.Contains(args, "dshow") {
		t.Fatalf("windows ffmpeg: bin=%q args=%v err=%v", bin, args, err)
	}

	if _, _, err := AudioCaptureCommand("linux", 10, "/tmp/in.wav", only()); err == nil {
		t.Fatalf("expected error when no recorder is installed")
	}
}

func TestTranscribeWithFallbackPrefersRegisteredTranscriber(t *testing.T) {
	prev := transcriber
	t.Cleanup(func() { SetTranscriber(prev) })

	SetTranscriber(&stubVoiceTranscriber{name: "cloud-stt", text: "deploy the release"})
	text, backend, err := TranscribeWithFallback(context.Background(), "/tmp/fake.wav", "en")
	if err != nil {
		t.Fatalf("TranscribeWithFallback: %v", err)
	}
	if text != "deploy the release" || backend != "cloud-stt" {
		t.Fatalf("got (%q, %q), want (deploy the release, cloud-stt)", text, backend)
	}
}
