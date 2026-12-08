package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/eventlog/zstdz"
)

// Each immutable manifest owns a directory of chunks. Hard links share a
// complete chunk with the previous generation or fork source. Removing a
// predecessor or relocating a whole session cannot invalidate another manifest.
type generationChunks struct {
	Meta      Session  `json:"session"`
	Directory string   `json:"directory"`
	Messages  []string `json:"messages"`
	Events    []string `json:"events"`
}

func stageGenerationChunks(root string, s *Session, source string) ([]byte, string, error) {
	dir, err := os.MkdirTemp(root, ".building-")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	name := ".parts-" + strings.TrimPrefix(filepath.Base(dir), ".building-")
	m := generationChunks{Meta: *s, Directory: name}
	m.Meta.Messages, m.Meta.Events = nil, nil
	m.Messages, err = storeHistoryRows(dir, source, s.Messages)
	if err == nil {
		m.Events, err = storeHistoryRows(dir, source, s.Events)
	}
	if err == nil {
		err = syncGenerationDir(dir)
	}
	if err == nil {
		var payload []byte
		payload, err = json.Marshal(m)
		if err == nil {
			parts := filepath.Join(root, name)
			if err := sealGenerationChunks(dir, parts); err != nil {
				return nil, "", err
			}
			return payload, parts, nil
		}
	}
	return nil, "", err
}

// Keep the first row independent even for a short conversation. Then group up
// to 32 rows, bounding the amount rewritten at a partial fork boundary.
func storeHistoryRows[T any](dir, source string, rows []T) ([]string, error) {
	var refs []string
	if rows != nil {
		refs = []string{}
	}
	for i := 0; i < len(rows); {
		end := min(i+32, len(rows))
		if i == 0 {
			end = 1
		}
		raw, err := json.Marshal(rows[i:end])
		if err != nil {
			return nil, err
		}
		if len(raw) > 1024 {
			encoded, err := zstdz.CompressFrame(raw)
			if err != nil {
				return nil, err
			}
			if len(encoded) < len(raw) {
				raw = encoded
			}
		}
		id := fmt.Sprintf("%x", sha256.Sum256(raw))
		target := filepath.Join(dir, id)
		if err := storeHistoryChunk(target, source, id, raw); err != nil {
			return nil, err
		}
		refs = append(refs, id)
		i = end
	}
	return refs, nil
}

func storeHistoryChunk(target, source, id string, data []byte) error {
	if source != "" {
		err := os.Link(filepath.Join(source, id), target)
		if err == nil || errors.Is(err, os.ErrExist) {
			return nil
		}
		// The content may be new, the parent may have been collected since
		// load, or this filesystem may lack hard links. We own the exact bytes.
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil // identical chunk repeated within the same generation
	}
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func decodeGenerationChunks(root string, body []byte) (*Session, error) {
	var m generationChunks
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	dirname := m.Directory
	if !strings.HasPrefix(dirname, ".parts-") || !ValidID(strings.TrimPrefix(dirname, ".parts-")) || len(m.Meta.Messages) != 0 || len(m.Meta.Events) != 0 {
		return nil, errors.New("invalid generation chunk manifest")
	}
	dir := filepath.Join(root, dirname)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("missing or invalid generation chunk directory %s", dirname)
	}
	m.Meta.Messages, err = loadHistoryRows[Message](dir, m.Messages)
	if err == nil {
		m.Meta.Events, err = loadHistoryRows[eventlog.WireEvent](dir, m.Events)
	}
	if err != nil {
		return nil, err
	}
	m.Meta.generationChunksDir = dir
	return &m.Meta, nil
}

func loadHistoryRows[T any](dir string, refs []string) ([]T, error) {
	var rows []T
	if refs != nil {
		rows = []T{}
	}
	for _, id := range refs {
		if len(id) != 2*sha256.Size {
			return nil, errors.New("invalid generation chunk digest")
		}
		if _, err := hex.DecodeString(id); err != nil {
			return nil, err
		}
		path := filepath.Join(dir, id)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("missing or invalid generation chunk %s", id)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != id {
			return nil, fmt.Errorf("corrupt generation chunk %s", id)
		}
		if !bytes.HasPrefix(data, []byte("[")) {
			data, err = zstdz.DecompressFrame(data)
			if err != nil {
				return nil, err
			}
		}
		var chunk []T
		if err := json.Unmarshal(data, &chunk); err != nil {
			return nil, err
		}
		if len(chunk) == 0 || len(chunk) > 32 {
			return nil, errors.New("invalid generation chunk length")
		}
		rows = append(rows, chunk...)
	}
	return rows, nil
}
