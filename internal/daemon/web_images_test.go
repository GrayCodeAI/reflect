package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type captureBrowserImages struct {
	engine.ChatClient
	mu    sync.Mutex
	calls [][]types.RelayMessage
}

func (c *captureBrowserImages) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, cfg types.ContinuationConfig) (*types.StreamResult, error) {
	c.mu.Lock()
	c.calls = append(c.calls, messages)
	c.mu.Unlock()
	return c.ChatClient.StreamChatContinue(ctx, messages, opts, cfg)
}

func browserPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	img.Set(0, 0, color.NRGBA{G: 125, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func sendImageTurn(t *testing.T, s *Server, req ChatRequest) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", testWebOrigin+"/v1/chat", bytes.NewReader(data))
	r.Header.Set("Content-Type", chatImageType)
	r.Header.Set("Authorization", "Bearer "+s.apiKey)
	r.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(w, r)
	return w
}

func TestBrowserImageAdmissionAndColdReplay(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := filepath.Join(t.TempDir(), "attachments")
	client := &captureBrowserImages{ChatClient: engine.NewMockClientForTest()}
	server := func() *Server {
		return New(Config{APIKey: "browser-key", BrowserPairingCode: "pair", BrowserImages: attachment.NewReusableFSStore(dir)}, func(req ChatRequest) (*engine.Session, error) {
			sess, err := daemonTestSessionFactory(nil)(req)
			if err == nil {
				sess.SetTestClient(client)
			}
			return sess, err
		})
	}
	s := server()
	pngData := browserPNG(t)
	image := ChatImage{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(pngData)}
	const prompt = "What color is this? 水色 🌻"
	result := sendImageTurn(t, s, ChatRequest{Prompt: prompt, Model: "gpt-4o", Images: []ChatImage{image, image}})
	id := result.Header().Get("X-Reflect-Session-ID")
	if result.Code != http.StatusOK || id == "" || !strings.Contains(result.Body.String(), "event: done") {
		t.Fatalf("image chat: %d %s", result.Code, result.Body)
	}
	_ = s.Stop(context.Background())
	objects, err := os.ReadDir(dir)
	if err != nil || len(objects) != 1 {
		t.Fatalf("expected one immutable object for two equal images, got %d: %v", len(objects), err)
	}
	s = server()
	defer s.Stop(context.Background())
	pre := "/web/sessions/" + id + "/messages/0/images/0"
	if resp := browserRequest(s, "GET", pre, "", "", ""); resp.Code != 401 {
		t.Fatalf("anonymous image preview: %d", resp.Code)
	}
	resp := browserRequest(s, "GET", pre, s.apiKey, "", "")
	if resp.Code != 200 || !bytes.Equal(resp.Body.Bytes(), pngData) || resp.Header().Get("Content-Type") != "image/png" || resp.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("saved image preview: status %d", resp.Code)
	}
	if err := session.Save(&session.Session{ID: "unrelated", Messages: []session.Message{{Role: "user", Content: "different session"}}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{strings.Replace(pre, id, "unrelated", 1), "/web/sessions/" + id + "/messages/0/images/7", "/web/sessions/" + id + "/messages/abc/images/0"} {
		if res := browserRequest(s, "GET", path, s.apiKey, "", ""); res.Code != 404 {
			t.Fatalf("unowned attachment at %s: %d", path, res.Code)
		}
	}
	page := browserRequest(s, "GET", "/v1/sessions/"+id+"/messages", s.apiKey, "", "")
	if !strings.Contains(page.Body.String(), `"images":[0]`) || strings.Contains(page.Body.String(), image.Data) {
		t.Fatalf("browser history did not expose a scoped index: %s", page.Body)
	}
	continued := browserRequest(s, "POST", "/v1/chat", s.apiKey, testWebOrigin, `{"prompt":"continue","session_id":"`+id+`"}`)
	if continued.Code != 200 || !strings.Contains(continued.Body.String(), "event: done") {
		t.Fatalf("cold continuation failed: %d %s", continued.Code, continued.Body)
	}
	saved, err := session.Load(id)
	if err != nil || len(saved.Messages) < 3 || saved.Messages[0].Content != prompt || len(saved.Messages[0].Images) != 1 ||
		saved.Messages[0].Images[0] != "data:image/png;base64,"+image.Data || len(saved.Messages[1].Images) != 1 {
		t.Fatalf("cold continuation lost the text or image blocks: %v", err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.calls) < 2 {
		t.Fatalf("model calls=%d", len(client.calls))
	}
	var imageCount int
	for _, msg := range client.calls[len(client.calls)-1] {
		for _, imageURL := range msg.Images {
			if imageURL == "data:image/png;base64,"+image.Data {
				imageCount++
			}
		}
	}
	if imageCount != 2 {
		t.Fatalf("cold model inference received %d of 2 images", imageCount)
	}
}

func TestBrowserRejectsInvalidImageBatchBeforeWriting(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	s := New(Config{APIKey: "secret", BrowserPairingCode: "pair", BrowserImages: attachment.NewReusableFSStore(dir)}, daemonTestSessionFactory(nil))
	defer s.Stop(context.Background())
	valid := ChatImage{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(browserPNG(t))}
	for _, tc := range []struct {
		model  string
		images []ChatImage
		code   int
	}{
		{"text-only", []ChatImage{valid}, 400},
		{"gpt-4o", []ChatImage{valid, {MediaType: "image/jpeg", Data: valid.Data}}, 400},
		{"gpt-4o", []ChatImage{{MediaType: "image/svg+xml", Data: valid.Data}}, 400},
		{"gpt-4o", []ChatImage{{MediaType: "image/png", Data: "/etc/passwd"}}, 400},
		{"gpt-4o", []ChatImage{{MediaType: "image/png", Data: "https://example.org/image.png"}}, 400},
		{"gpt-4o", []ChatImage{valid, valid, valid, valid, valid}, 413},
	} {
		r := sendImageTurn(t, s, ChatRequest{Model: tc.model, Images: tc.images})
		if r.Code != tc.code || r.Header().Get("X-Reflect-Session-ID") != "" {
			t.Fatalf("invalid image chat: status=%d body=%s", r.Code, r.Body)
		}
	}
	objects, err := os.ReadDir(dir)
	if err != nil || len(objects) != 0 {
		t.Fatalf("invalid batch wrote objects: %v %v", objects, err)
	}
}
