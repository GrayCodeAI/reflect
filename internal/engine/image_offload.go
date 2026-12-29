package engine

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
	relayengine "github.com/GrayCodeAI/relay-go/engine"
)

// DefaultMaxInlineImages caps inline images retained in active model history
// before oldest image blocks are offloaded to placeholders (and AttachmentFSStore).
const DefaultMaxInlineImages = 8

// defaultMaxInlineImageBytes caps aggregate inline image payload bytes retained
// in active conversation history (12 MiB).
const defaultMaxInlineImageBytes = 12 * 1024 * 1024

// ImageOffloadResult reports how many historical images were persisted/offloaded.
type ImageOffloadResult struct {
	OffloadedCount int
	AttachmentIDs  []attachment.ID
}

type imageSlot struct {
	msgIdx  int
	inImgs  bool
	slotIdx int
}

// OffloadExcessImages retains at most maxRetained newest inline images in msgs,
// offloading older image payloads (data URLs) into store when available and
// leaving deterministic text placeholders in the message content.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-compaction-image-offload.
func OffloadExcessImages(ctx context.Context, msgs []types.RelayMessage, store attachment.Store, maxRetained int) ([]types.RelayMessage, ImageOffloadResult) {
	return offloadExcessImagesWithBudget(ctx, msgs, store, maxRetained, 0)
}

func offloadExcessImagesWithBudget(ctx context.Context, msgs []types.RelayMessage, store attachment.Store, maxImages, maxBytes int) ([]types.RelayMessage, ImageOffloadResult) {
	if maxImages < 0 {
		maxImages = 0
	}
	slots := collectImageSlots(msgs)
	if len(slots) == 0 {
		return msgs, ImageOffloadResult{}
	}
	rawSizes := make([]int, len(slots))
	for i, s := range slots {
		var u string
		if s.inImgs {
			u = msgs[s.msgIdx].Images[s.slotIdx]
		} else if part := msgs[s.msgIdx].ContentParts[s.slotIdx]; part.ImageURL != nil {
			u = part.ImageURL.URL
		}
		_, raw := decodeDataURLImage(u)
		if len(raw) > 0 {
			rawSizes[i] = len(raw)
		} else {
			rawSizes[i] = len(u)
		}
	}
	count := relayengine.RequiredImageOffload(rawSizes, false, maxImages, maxBytes)
	if count <= 0 {
		return msgs, ImageOffloadResult{}
	}
	return offloadImageCount(ctx, msgs, store, count, slots)
}

func collectImageSlots(msgs []types.RelayMessage) []imageSlot {
	var slots []imageSlot
	for mi, m := range msgs {
		if m.Role == "assistant" {
			continue
		}
		for ii, img := range m.Images {
			if strings.TrimSpace(img) != "" {
				slots = append(slots, imageSlot{msgIdx: mi, inImgs: true, slotIdx: ii})
			}
		}
		for pi, part := range m.ContentParts {
			if part.Type == "image_url" && part.ImageURL != nil && strings.TrimSpace(part.ImageURL.URL) != "" {
				slots = append(slots, imageSlot{msgIdx: mi, inImgs: false, slotIdx: pi})
			}
		}
	}
	return slots
}

func offloadImageCount(ctx context.Context, msgs []types.RelayMessage, store attachment.Store, count int, slots []imageSlot) ([]types.RelayMessage, ImageOffloadResult) {
	if count <= 0 || len(slots) == 0 {
		return msgs, ImageOffloadResult{}
	}
	toOffload := slots[:min(count, len(slots))]
	dropImgs := make(map[int]map[int]bool)
	dropParts := make(map[int]map[int]bool)
	for _, s := range toOffload {
		if s.inImgs {
			if dropImgs[s.msgIdx] == nil {
				dropImgs[s.msgIdx] = make(map[int]bool)
			}
			dropImgs[s.msgIdx][s.slotIdx] = true
		} else {
			if dropParts[s.msgIdx] == nil {
				dropParts[s.msgIdx] = make(map[int]bool)
			}
			dropParts[s.msgIdx][s.slotIdx] = true
		}
	}

	out := make([]types.RelayMessage, len(msgs))
	copy(out, msgs)
	var res ImageOffloadResult
	imgNum := 0

	for mi := range out {
		imgsToDrop := dropImgs[mi]
		partsToDrop := dropParts[mi]
		if len(imgsToDrop) == 0 && len(partsToDrop) == 0 {
			continue
		}
		m := out[mi]
		var notes []string

		if len(imgsToDrop) > 0 {
			kept := make([]string, 0, len(m.Images))
			for ii, raw := range m.Images {
				if !imgsToDrop[ii] {
					kept = append(kept, raw)
					continue
				}
				imgNum++
				note, attID := persistAndDescribeOffloadedImage(ctx, store, raw, imgNum)
				if attID != "" {
					res.AttachmentIDs = append(res.AttachmentIDs, attID)
				}
				notes = append(notes, note)
				res.OffloadedCount++
			}
			m.Images = kept
		}

		if len(partsToDrop) > 0 {
			kept := make([]types.ContentPart, 0, len(m.ContentParts))
			for pi, part := range m.ContentParts {
				if !partsToDrop[pi] || part.ImageURL == nil {
					kept = append(kept, part)
					continue
				}
				imgNum++
				note, attID := persistAndDescribeOffloadedImage(ctx, store, part.ImageURL.URL, imgNum)
				if attID != "" {
					res.AttachmentIDs = append(res.AttachmentIDs, attID)
				}
				kept = append(kept, types.ContentPart{Type: "text", Text: note})
				res.OffloadedCount++
			}
			m.ContentParts = kept
		}

		if len(notes) > 0 {
			joined := strings.Join(notes, "\n")
			if strings.TrimSpace(m.Content) == "" {
				m.Content = joined
			} else {
				m.Content = m.Content + "\n" + joined
			}
		}
		out[mi] = m
	}

	return out, res
}

func persistAndDescribeOffloadedImage(ctx context.Context, store attachment.Store, urlOrData string, index int) (string, attachment.ID) {
	mediaType, raw := decodeDataURLImage(urlOrData)
	if store != nil && len(raw) > 0 {
		ref, err := store.SaveImage(ctx, attachment.SaveImage{
			Data:      raw,
			MediaType: attachment.ImageMediaType(mediaType),
			Name:      fmt.Sprintf("offloaded-image-%d", index),
		})
		if err == nil {
			return fmt.Sprintf("[Offloaded image #%d: ref=%s, %s, %dx%d (%d bytes) — omitted from active request to reduce image pressure]",
				index, ref.AttachmentID, ref.MediaType, ref.Width, ref.Height, ref.Bytes), ref.AttachmentID
		}
	}
	if mediaType == "" {
		mediaType = "image"
	}
	return fmt.Sprintf("[Offloaded image #%d (%s) — omitted from active request to reduce image pressure]", index, mediaType), ""
}

func decodeDataURLImage(s string) (mediaType string, data []byte) {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "data:") {
		return "", nil
	}
	rest := strings.TrimPrefix(trimmed, "data:")
	semi := strings.Index(rest, ";base64,")
	if semi < 0 {
		return "", nil
	}
	mt := rest[:semi]
	payload := rest[semi+len(";base64,"):]
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return mt, nil
	}
	return mt, decoded
}

func defaultSessionAttachmentStore(sess *Session) attachment.Store {
	if sess == nil {
		return nil
	}
	dir := sess.evalStateDir
	if dir == "" && sess.tools != nil && sess.tools.WorkingDir() != "" {
		dir = filepath.Join(storage.ProjectCacheDir(sess.tools.WorkingDir()), "attachments")
	}
	if dir == "" {
		dir = filepath.Join(storage.CacheDir(), "attachments")
	} else {
		dir = filepath.Join(dir, "attachments")
	}
	return attachment.NewReusableFSStore(dir)
}

// OffloadOldestImages shrinks retained inline images to at most maxRetained (and
// defaultMaxInlineImageBytes), persisting image blobs into the session's attachment
// store and leaving deterministic placeholders.
func (s *Session) OffloadOldestImages(ctx context.Context, maxRetained int) ImageOffloadResult {
	if s == nil || s.Persistence() == nil {
		return ImageOffloadResult{}
	}
	msgs := s.Persistence().RawMessages()
	updated, res := offloadExcessImagesWithBudget(ctx, msgs, defaultSessionAttachmentStore(s), maxRetained, defaultMaxInlineImageBytes)
	s.applyImageOffloadResult(updated, res)
	return res
}

func (s *Session) offloadExactOldestImages(ctx context.Context, count int) ImageOffloadResult {
	if s == nil || s.Persistence() == nil || count <= 0 {
		return ImageOffloadResult{}
	}
	msgs := s.Persistence().RawMessages()
	slots := collectImageSlots(msgs)
	updated, res := offloadImageCount(ctx, msgs, defaultSessionAttachmentStore(s), count, slots)
	s.applyImageOffloadResult(updated, res)
	return res
}

func (s *Session) applyImageOffloadResult(updated []types.RelayMessage, res ImageOffloadResult) {
	if res.OffloadedCount > 0 {
		s.Persistence().SetRawMessages(updated)
		if j := s.Persistence().Journal(); j != nil {
			j.AppendContextInjected(fmt.Sprintf("offloaded %d oldest image(s) to attachment store", res.OffloadedCount))
		}
	}
}
