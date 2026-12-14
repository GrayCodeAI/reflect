package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func testPNGDataURL(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestOffloadExcessImages_PersistsOldestAndKeepsNewest(t *testing.T) {
	store := attachment.NewReusableFSStore(t.TempDir())
	img1 := testPNGDataURL(t, 2, 2)
	img2 := testPNGDataURL(t, 3, 3)
	img3 := testPNGDataURL(t, 4, 4)

	msgs := []types.RelayMessage{
		{Role: "user", Content: "first", Images: []string{img1}},
		{Role: "assistant", Content: "ack"},
		{Role: "user", Content: "second", Images: []string{img2, img3}},
	}

	updated, res := OffloadExcessImages(context.Background(), msgs, store, 1)
	if res.OffloadedCount != 2 {
		t.Fatalf("OffloadedCount = %d, want 2", res.OffloadedCount)
	}
	if len(res.AttachmentIDs) != 2 {
		t.Fatalf("expected 2 persisted attachment IDs, got %+v", res.AttachmentIDs)
	}
	if len(updated[0].Images) != 0 {
		t.Fatalf("oldest message should have 0 retained images, got %d", len(updated[0].Images))
	}
	if !strings.Contains(updated[0].Content, "Offloaded image #1") || !strings.Contains(updated[0].Content, "2x2") {
		t.Fatalf("expected offloaded image #1 placeholder with dimensions, got %q", updated[0].Content)
	}
	if len(updated[2].Images) != 1 || updated[2].Images[0] != img3 {
		t.Fatalf("newest image not retained verbatim: %+v", updated[2].Images)
	}
	if !strings.Contains(updated[2].Content, "Offloaded image #2") {
		t.Fatalf("expected offloaded image #2 placeholder, got %q", updated[2].Content)
	}
}

func TestSession_OffloadOldestImages(t *testing.T) {
	t.Setenv("REFLECT_CACHE_DIR", t.TempDir())
	sess := NewSession("test", "claude-sonnet-4", "sys", nil)
	img := testPNGDataURL(t, 2, 2)
	sess.Persistence().SetRawMessages([]types.RelayMessage{
		{Role: "user", Content: "one", Images: []string{img}},
		{Role: "user", Content: "two", Images: []string{img}},
	})

	res := sess.OffloadOldestImages(context.Background(), 1)
	if res.OffloadedCount != 1 {
		t.Fatalf("OffloadedCount = %d, want 1", res.OffloadedCount)
	}
	msgs := sess.Persistence().RawMessagesView()
	if len(msgs[0].Images) != 0 || len(msgs[1].Images) != 1 {
		t.Fatalf("unexpected remaining images: msg0=%d msg1=%d", len(msgs[0].Images), len(msgs[1].Images))
	}
}
