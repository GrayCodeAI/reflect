package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/stt"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// Env gates for opt-in backend wiring (Gap-05). Off by default so the default
// tool behavior is unchanged: unwired seams still fail safe with a clear error.
// Setting a gate to "1" wires the matching tool seam to the Relay engine
// facade. Credentials and endpoint come from the companion env vars; no new
// secret store path is introduced.
const (
	EnvMediaGate = "REFLECT_MEDIA"
	EnvSTTGate   = "REFLECT_STT"
)

// Companion credential/endpoint env vars read by wireOptionalBackends.
const (
	envMediaAPIKey  = "REFLECT_MEDIA_API_KEY"
	envMediaBaseURL = "REFLECT_MEDIA_BASE_URL"
	envMediaModel   = "REFLECT_MEDIA_MODEL"
	envSTTAPIKey    = "REFLECT_STT_API_KEY" // #nosec G101 -- env-var name, not a credential value
	envSTTBaseURL   = "REFLECT_STT_BASE_URL"
	envSTTModel     = "REFLECT_STT_MODEL"
)

// MediaEngineBuildTagEnabled is retained for compatibility with status
// surfaces written against the old build-tagged wiring: the Relay facade
// wiring is now ALWAYS compiled into this binary (this file has no build
// tag), so the value is unconditionally true. It no longer gates anything —
// enabling a backend is purely the REFLECT_MEDIA / REFLECT_STT env gates
// above. Passing a legacy build tag such as media_engine to the compiler
// is a harmless no-op.
const MediaEngineBuildTagEnabled = true

// relayMediaClient is the Relay media facade as reached through *gateway.Gateway
// (whose GenerateImage/Transcribe methods have exactly these signatures). The
// concrete *relayengine.Engine satisfies the same signatures via type aliases
// in gateway, so tests can pass either. Defining the seam here keeps cmd from
// importing Relay directly and keeps gateway from importing internal/tool.
type relayMediaClient interface {
	GenerateImage(ctx context.Context, req gateway.GenerateImageRequest) ([]gateway.GenerateImageResult, error)
	Transcribe(ctx context.Context, req gateway.TranscribeRequest) (string, error)
}

// routerMediaEngine implements tool.MediaEngine against the Relay engine
// facade's image-generation backend. Video generation has no Relay facade
// (verified against relay v1.0.0: engine/media.go exposes only GenerateImage
// and Transcribe), so it preserves the unwired fail-safe error.
type routerMediaEngine struct {
	eng     relayMediaClient
	apiKey  string
	baseURL string
	model   string
}

func (e *routerMediaEngine) Name() string { return "relay" }

func (e *routerMediaEngine) GenerateImage(ctx context.Context, prompt, source string, opts tool.MediaOptions) ([]tool.MediaResult, error) {
	if source != "" {
		return nil, fmt.Errorf("image editing via the relay backend is not supported; generate a new image instead")
	}
	n := opts.Count
	if n <= 0 {
		n = 1
	}
	res, err := e.eng.GenerateImage(ctx, gateway.GenerateImageRequest{
		MediaOptions: gateway.MediaOptions{APIKey: e.apiKey, BaseURL: e.baseURL},
		Prompt:       prompt,
		Model:        e.model,
		Size:         mediaSize(opts),
		N:            n,
	})
	if err != nil {
		return nil, err
	}
	out := make([]tool.MediaResult, 0, len(res))
	for _, r := range res {
		out = append(out, tool.MediaResult{Data: r.Image, URL: r.ProviderURL, Kind: "image", MIME: "image/png"})
	}
	return out, nil
}

func (e *routerMediaEngine) GenerateVideo(_ context.Context, _, _ string, _ tool.MediaOptions) ([]tool.MediaResult, error) {
	return nil, fmt.Errorf("video generation via the relay backend is not wired; no video backend installed")
}

// routerTranscriber implements stt.Transcriber against the Relay engine
// facade's audio-transcription backend.
type routerTranscriber struct {
	eng     relayMediaClient
	apiKey  string
	baseURL string
	model   string
}

func (t *routerTranscriber) Name() string { return "relay" }

func (t *routerTranscriber) Transcribe(ctx context.Context, localPath, language string) (string, error) {
	audio, err := os.ReadFile(localPath)
	if err != nil {
		return "", fmt.Errorf("read audio for transcription: %w", err)
	}
	return t.eng.Transcribe(ctx, gateway.TranscribeRequest{
		MediaOptions: gateway.MediaOptions{APIKey: t.apiKey, BaseURL: t.baseURL},
		Audio:        audio,
		FileName:     filepath.Base(localPath),
		Model:        t.model,
		Language:     language,
	})
}

// wireOptionalBackends installs env-gated media/STT backends onto the shared
// tool/stt seams. It is a no-op unless the corresponding env gate is "1" (or
// eng is nil). Called once per CLI invocation from the cmd composition root
// (rootCmd.PersistentPreRunE via wireOptionalMediaBackends); gateway.New
// itself is called from internal/config and internal/engine, which cannot
// import this code without recreating the tool -> config -> gateway cycle
// that this placement breaks by construction.
func wireOptionalBackends(eng relayMediaClient) {
	if eng == nil {
		return
	}
	if os.Getenv(EnvMediaGate) == "1" {
		tool.SetMediaEngine(&routerMediaEngine{
			eng:     eng,
			apiKey:  os.Getenv(envMediaAPIKey),
			baseURL: os.Getenv(envMediaBaseURL),
			model:   os.Getenv(envMediaModel),
		})
	}
	if os.Getenv(EnvSTTGate) == "1" {
		stt.SetTranscriber(&routerTranscriber{
			eng:     eng,
			apiKey:  os.Getenv(envSTTAPIKey),
			baseURL: os.Getenv(envSTTBaseURL),
			model:   os.Getenv(envSTTModel),
		})
	}
}

// wireOptionalMediaBackends is the production entry point: when neither gate
// is open it returns immediately (no engine construction, seams stay nil);
// otherwise it builds one gateway — through gateway.New, so the reflect
// credential-store identity is declared exactly as on every other
// construction path — and wires the gated seams from it. The Relay media
// facade is stateless (credentials/endpoint travel per call), so a dedicated
// gateway here is safe and does not need the session's settings gateways. A
// construction failure leaves the seams unwired (fail-safe); doctor then
// names the env gate / credential vars as the missing prerequisite.
func wireOptionalMediaBackends() {
	if os.Getenv(EnvMediaGate) != "1" && os.Getenv(EnvSTTGate) != "1" {
		return
	}
	gw, err := gateway.New(context.Background(), nil)
	if err != nil {
		slog.Warn("media/STT backend wiring skipped: relay engine construction failed", "error", err)
		return
	}
	wireOptionalBackends(gw)
}

// mediaSize maps MediaOptions to an OpenAI-compatible size token. It is a
// best-effort heuristic; callers can pin a resolution directly.
func mediaSize(opts tool.MediaOptions) string {
	switch opts.AspectRatio {
	case "16:9":
		return "1792x1024"
	case "9:16":
		return "1024x1792"
	default:
		return "1024x1024"
	}
}
