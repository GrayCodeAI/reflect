package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/acp"
	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/session"
)

const chatImageType = "application/vnd.reflect.image-chat+json"

// ChatImage admits canonical base64 bytes. A URL or filesystem path cannot be
// resolved through this input.
type ChatImage struct {
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

func (s *Server) decodeChat(w http.ResponseWriter, r *http.Request, req *ChatRequest) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != chatImageType {
		if !decodeJSONBody(w, r, req) {
			return false
		}
		if len(req.Images) != 0 {
			writeJSON(w, http.StatusUnsupportedMediaType, ErrorResponse{Error: "use the browser image chat media type for image uploads"})
			return false
		}
		return true
	}
	if !s.browser || s.browserImages == nil {
		writeJSON(w, http.StatusUnsupportedMediaType, ErrorResponse{Error: "image chat unavailable"})
		return false
	}
	limits := s.browserImages.ImageLimits()
	limit := int64(maxRequestBodyBytes + base64.StdEncoding.EncodedLen(limits.MaxMessageImageBytes) + 4*limits.MaxImagesPerMessage)
	wire := struct {
		*ChatRequest
		Images json.RawMessage `json:"images"`
	}{ChatRequest: req}
	if !decodeJSONLimit(w, r, &wire, limit) {
		return false
	}
	if len(req.Prompt)+len(req.SessionID)+len(req.CWD)+len(req.Model)+len(req.Agent)+len(req.Autonomy) > maxRequestBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, ErrorResponse{Error: "image chat exceeds the message limits"})
		return false
	}
	// Bound the item count before growing a slice from an untrusted array.
	// RawMessage has already validated the complete JSON value.
	d := json.NewDecoder(bytes.NewReader(wire.Images))
	d.DisallowUnknownFields()
	tok, err := d.Token()
	if err != nil || tok != json.Delim('[') {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "expected an images array"})
		return false
	}
	for d.More() {
		if len(req.Images) >= limits.MaxImagesPerMessage {
			writeJSON(w, http.StatusRequestEntityTooLarge, ErrorResponse{Error: "too many images in one turn"})
			return false
		}
		var image ChatImage
		if err := d.Decode(&image); err != nil {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid image block"})
			return false
		}
		if len(image.Data) > base64.StdEncoding.EncodedLen(limits.MaxImageBytes) {
			writeJSON(w, http.StatusRequestEntityTooLarge, ErrorResponse{Error: "image exceeds the byte limit"})
			return false
		}
		req.Images = append(req.Images, image)
	}
	return true
}

func (s *Server) admitChatImages(w http.ResponseWriter, r *http.Request, sess *engine.Session, req ChatRequest) bool {
	if !sess.SupportsVision() {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "the selected model does not support image input"})
		return false
	}
	blocks := make([]acp.AcpContentBlock, len(req.Images))
	for i, image := range req.Images {
		blocks[i] = acp.AcpContentBlock{Type: "image", Data: image.Data, MimeType: image.MediaType}
	}
	content, err := acp.AdmitAcpPrompt(r.Context(), s.browserImages, blocks, true, r.Context().Done())
	if err != nil {
		var ce *acp.ContentError
		if errors.As(err, &ce) && ce.Kind == acp.FailureInvalid {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ce.Msg, Code: string(attachment.CodeOf(err))})
		} else {
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "unable to store image attachments"})
		}
		return false
	}
	// Each accepted image is a separate journaled user record, as in ACP.
	// This also keeps a 20 MiB image batch below the per-record JSONL limit.
	text := req.Prompt
	if len(text) > maxRequestBodyBytes/6 {
		// Go JSON encoding can expand a text byte into six escaped bytes.
		// Leave room for the largest accepted image in its own durable row.
		sess.AddUser(text)
		text = ""
	}
	for i, block := range content {
		sess.AddUserWithAttachment(text, req.Images[i].Data, string(block.Attachment.MediaType))
		text = ""
	}
	return true
}

func (s *Server) browserImagePolicy(w http.ResponseWriter, _ *http.Request) {
	if s.browserImages == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
		return
	}
	p := s.browserImages.ImageLimits()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": true, "media_types": p.MediaTypes, "max_image_bytes": p.MaxImageBytes,
		"max_images": p.MaxImagesPerMessage, "max_total_bytes": p.MaxMessageImageBytes,
	})
}

func splitStoredImage(src string) (attachment.ImageMediaType, string, bool) {
	header, data, ok := strings.Cut(src, ",")
	media, hasData := strings.CutPrefix(header, "data:")
	media, hasEncoding := strings.CutSuffix(media, ";base64")
	mt := attachment.ImageMediaType(media)
	return mt, data, ok && hasData && hasEncoding && slices.Contains(attachment.AllMediaTypes, mt)
}

func (s *Server) previewChatImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	message, messageErr := strconv.Atoi(r.PathValue("message"))
	index, imageErr := strconv.Atoi(r.PathValue("image"))
	if s.browserImages == nil || !validSessionID(id) || messageErr != nil || imageErr != nil || message < 0 || index < 0 {
		http.NotFound(w, r)
		return
	}
	saved, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}
	if message >= len(saved.Messages) || saved.Messages[message].Role != "user" || index >= len(saved.Messages[message].Images) {
		http.NotFound(w, r)
		return
	}
	mt, encoded, ok := splitStoredImage(saved.Messages[message].Images[index])
	if !ok || len(encoded) > base64.StdEncoding.EncodedLen(s.browserImages.ImageLimits().MaxImageBytes) {
		http.NotFound(w, r)
		return
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err == nil {
		input := attachment.SaveImage{MediaType: mt, Data: data}
		var ref attachment.Ref
		ref, err = attachment.Reference(input)
		if err == nil {
			stored, readErr := s.browserImages.ReadImage(r.Context(), ref)
			switch attachment.CodeOf(readErr) {
			case attachment.CodeNotFound:
				// Older native sessions contain only inline bytes. Apply the
				// same raster policy before previewing that historical data.
				err = s.browserImages.ValidateImage(r.Context(), input)
			default:
				err = readErr
				data = stored.Data
			}
		}
	}
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: "saved image unavailable"})
		return
	}
	w.Header().Set("Content-Type", string(mt))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}
