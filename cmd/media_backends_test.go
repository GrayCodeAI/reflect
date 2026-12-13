package cmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/stt"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/relay/credentials"
	relayengine "github.com/GrayCodeAI/relay/engine"
)

// fakeMediaUpstream is an OpenAI-compatible httptest server standing in for
// the image/transcription endpoint the Relay facade calls. It records the
// last image request so tests can assert the adapter's size/model/auth
// mapping reached the wire unchanged.
type fakeMediaUpstream struct {
	srv *httptest.Server

	lastImageModel string
	lastImageSize  string
	lastImageAuth  string
	lastSTTModel   string
}

func newFakeMediaUpstream(t *testing.T) *fakeMediaUpstream {
	t.Helper()
	f := &fakeMediaUpstream{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/images/generations", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
			N      int    `json:"n"`
			Size   string `json:"size"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("image request decode: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.lastImageModel = req.Model
		f.lastImageSize = req.Size
		f.lastImageAuth = r.Header.Get("Authorization")
		pngB64 := base64.StdEncoding.EncodeToString([]byte("fakepng"))
		fmt.Fprintf(w, `{"created":1,"data":[{"b64_json":%q}]}`, pngB64)
	})
	mux.HandleFunc("/v1/audio/transcriptions", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("transcription multipart parse: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.lastSTTModel = r.FormValue("model")
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("transcription file part: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		if header.Filename != "voice.ogg" {
			t.Errorf("transcription filename = %q, want voice.ogg", header.Filename)
		}
		fmt.Fprint(w, `{"text":"hello world"}`)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// newRelayMediaClient builds a real Relay engine (the concrete
// *relayengine.Engine the facade methods live on) and reaches it the way
// production wiring does: through gateway.NewFromEngine. Image/transcription
// calls are stateless in the facade, so the httptest BaseURL is the only
// upstream behavior under test.
func newRelayMediaClient(t *testing.T) relayMediaClient {
	t.Helper()
	eng, err := relayengine.New(relayengine.Options{SecretStore: &credentials.MapStore{}})
	if err != nil {
		t.Fatalf("relayengine.New: %v", err)
	}
	return gateway.NewFromEngine(eng)
}

func clearMediaSeams(t *testing.T) {
	t.Helper()
	tool.SetMediaEngine(nil)
	stt.SetTranscriber(nil)
	t.Cleanup(func() {
		tool.SetMediaEngine(nil)
		stt.SetTranscriber(nil)
	})
}

func TestRouterMediaEngineGenerateImageEndToEnd(t *testing.T) {
	clearMediaSeams(t)
	upstream := newFakeMediaUpstream(t)
	adapter := &routerMediaEngine{
		eng:     newRelayMediaClient(t),
		apiKey:  "test-key",
		baseURL: upstream.srv.URL,
		model:   "dall-e-3",
	}

	results, err := adapter.GenerateImage(context.Background(), "a cat", "", tool.MediaOptions{AspectRatio: "16:9", Count: 1})
	if err != nil {
		t.Fatalf("GenerateImage: %v", err)
	}
	if len(results) != 1 || string(results[0].Data) != "fakepng" || results[0].Kind != "image" || results[0].MIME != "image/png" {
		t.Fatalf("GenerateImage results = %+v, want one fakepng image result", results)
	}
	if upstream.lastImageModel != "dall-e-3" || upstream.lastImageSize != "1792x1024" || upstream.lastImageAuth != "Bearer test-key" {
		t.Fatalf("upstream saw model=%q size=%q auth=%q, want dall-e-3 / 1792x1024 (16:9 mapping) / Bearer test-key",
			upstream.lastImageModel, upstream.lastImageSize, upstream.lastImageAuth)
	}
}

func TestRouterMediaEngineVideoAndEditingStayHonest(t *testing.T) {
	clearMediaSeams(t)
	adapter := &routerMediaEngine{eng: newRelayMediaClient(t)}

	if _, err := adapter.GenerateVideo(context.Background(), "waves", "", tool.MediaOptions{}); err == nil || !strings.Contains(err.Error(), "not wired") {
		t.Fatalf("GenerateVideo error = %v, want honest not-wired error (no Relay video facade)", err)
	}
	if _, err := adapter.GenerateImage(context.Background(), "p", "source.png", tool.MediaOptions{}); err == nil || !strings.Contains(err.Error(), "image editing") {
		t.Fatalf("GenerateImage with source error = %v, want image-editing-not-supported error", err)
	}
}

func TestRouterTranscriberEndToEnd(t *testing.T) {
	clearMediaSeams(t)
	upstream := newFakeMediaUpstream(t)
	adapter := &routerTranscriber{
		eng:     newRelayMediaClient(t),
		apiKey:  "test-key",
		baseURL: upstream.srv.URL,
		model:   "whisper-1",
	}

	audioPath := filepath.Join(t.TempDir(), "voice.ogg")
	if err := os.WriteFile(audioPath, []byte("audiobytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := adapter.Transcribe(context.Background(), audioPath, "en")
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if text != "hello world" {
		t.Fatalf("Transcribe = %q, want hello world", text)
	}
	if upstream.lastSTTModel != "whisper-1" {
		t.Fatalf("upstream STT model = %q, want whisper-1", upstream.lastSTTModel)
	}

	if _, err := adapter.Transcribe(context.Background(), filepath.Join(t.TempDir(), "missing.ogg"), ""); err == nil || !strings.Contains(err.Error(), "read audio") {
		t.Fatalf("Transcribe missing file error = %v, want read-audio error", err)
	}
}

func TestWireOptionalBackendsEnvGateOffStaysUnwired(t *testing.T) {
	clearMediaSeams(t)
	t.Setenv(EnvMediaGate, "")
	t.Setenv(EnvSTTGate, "")

	wireOptionalBackends(newRelayMediaClient(t))

	if tool.MediaBackendAvailable() {
		t.Fatal("media seam wired with REFLECT_MEDIA unset; want fail-safe unwired")
	}
	if stt.Enabled() {
		t.Fatal("stt seam wired with REFLECT_STT unset; want fail-safe unwired")
	}
	if _, err := stt.Transcribe(context.Background(), "voice.ogg", ""); err == nil || !strings.Contains(err.Error(), "REFLECT_STT") || strings.Contains(err.Error(), "media_engine") {
		t.Fatalf("stt.Transcribe error = %v, want backend-not-configured naming REFLECT_STT with no build-tag prerequisite", err)
	}

	// A nil client is a no-op even with the gates open: construction
	// failure must leave the seams nil, never install a broken adapter.
	t.Setenv(EnvMediaGate, "1")
	t.Setenv(EnvSTTGate, "1")
	wireOptionalBackends(nil)
	if tool.MediaBackendAvailable() || stt.Enabled() {
		t.Fatal("wireOptionalBackends(nil) installed a seam; want no-op")
	}
}

func TestWireOptionalBackendsEnvGateOnWiresEndToEnd(t *testing.T) {
	clearMediaSeams(t)
	upstream := newFakeMediaUpstream(t)
	t.Setenv(EnvMediaGate, "1")
	t.Setenv(EnvSTTGate, "1")
	t.Setenv(envMediaAPIKey, "test-key")
	t.Setenv(envMediaBaseURL, upstream.srv.URL)
	t.Setenv(envMediaModel, "dall-e-3")
	t.Setenv(envSTTAPIKey, "test-key")
	t.Setenv(envSTTBaseURL, upstream.srv.URL)
	t.Setenv(envSTTModel, "whisper-1")

	wireOptionalBackends(newRelayMediaClient(t))

	if !tool.MediaBackendAvailable() || tool.MediaEngineName() != "relay" {
		t.Fatalf("media seam after REFLECT_MEDIA=1: available=%v name=%q, want wired relay", tool.MediaBackendAvailable(), tool.MediaEngineName())
	}
	if !stt.Enabled() || stt.TranscriberName() != "relay" {
		t.Fatalf("stt seam after REFLECT_STT=1: enabled=%v name=%q, want wired relay", stt.Enabled(), stt.TranscriberName())
	}

	// STT through the installed seam, end to end.
	audioPath := filepath.Join(t.TempDir(), "voice.ogg")
	if err := os.WriteFile(audioPath, []byte("audiobytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := stt.Transcribe(context.Background(), audioPath, "")
	if err != nil || text != "hello world" {
		t.Fatalf("stt.Transcribe through wired seam = %q, %v; want hello world", text, err)
	}

	// Media through the GenerateMedia tool (persistence included).
	outDir := t.TempDir()
	out, err := (tool.GenerateMediaTool{}).Execute(context.Background(), json.RawMessage(
		fmt.Sprintf(`{"kind":"image","prompt":"a cat","output_path":%q}`, outDir),
	))
	if err != nil {
		t.Fatalf("GenerateMedia through wired seam: %v", err)
	}
	if !strings.Contains(out, `"engine": "relay"`) || !strings.Contains(out, ".png") {
		t.Fatalf("GenerateMedia output = %s, want relay engine with a persisted .png asset", out)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("output dir entries = %v, %v; want exactly one persisted asset", entries, err)
	}
	if data, err := os.ReadFile(filepath.Join(outDir, entries[0].Name())); err != nil || string(data) != "fakepng" {
		t.Fatalf("persisted asset = %q, %v; want fakepng bytes from the fake upstream", data, err)
	}
}

func TestGatewayNilMediaCallsFailSafe(t *testing.T) {
	var gw *gateway.Gateway
	if _, err := gw.GenerateImage(context.Background(), gateway.GenerateImageRequest{}); err == nil || !strings.Contains(err.Error(), "no relay engine") {
		t.Fatalf("nil gateway GenerateImage error = %v, want no-relay-engine error", err)
	}
	if _, err := gw.Transcribe(context.Background(), gateway.TranscribeRequest{}); err == nil || !strings.Contains(err.Error(), "no relay engine") {
		t.Fatalf("nil gateway Transcribe error = %v, want no-relay-engine error", err)
	}
	if got := gateway.NewFromEngine(nil); got != nil {
		t.Fatalf("NewFromEngine(nil) = %+v, want nil", got)
	}
}
