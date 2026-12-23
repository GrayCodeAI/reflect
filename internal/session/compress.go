package session

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog/zstdz"
	"github.com/GrayCodeAI/reflect/internal/safewrite"
)

// CompressOldSessions compresses session files older than maxAge into the
// .jsonl.zstd encoding, which every reader of the store knows.
// Returns the number of sessions compressed.
func CompressOldSessions(maxAge time.Duration) (int, error) {
	dir := sessionsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}

	compressed := 0
	cutoff := time.Now().Add(-maxAge)

	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		switch filepath.Ext(path) {
		case ".gz":
			_ = restoreGzipped(path)
		case ".jsonl":
			info, err := e.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
			if compressFile(path, info.ModTime()) == nil {
				compressed++
			}
		}
	}
	return compressed, nil
}

// DecompressSession loads a session that CompressOldSessions compressed.
func DecompressSession(id string) (*Session, error) {
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	if _, err := os.Stat(jsonlPathForCompressed(id, true)); err != nil {
		return nil, fmt.Errorf("no compressed session found for %s", id)
	}
	return Load(id)
}

// compressFile replaces a .jsonl session with its .jsonl.zstd encoding. The
// lines that fileSummary shows in the session list stay plain text.
func compressFile(path string, modTime time.Time) error {
	dst := path + ".zstd"
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("%s already exists", dst)
	}
	if detectCompression(path) == JsonlCompressionZstd {
		return os.Rename(path, dst) // an older SaveWithZstd wrote it under this name
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path built from sessionsDir() + directory entry name from os.ReadDir
	if err != nil {
		return err
	}
	plain := 0
	for range 10 {
		end := bytes.IndexByte(data[plain:], '\n')
		if end < 0 {
			break
		}
		var row struct{ Role, Content string }
		_ = json.Unmarshal(data[plain:plain+end], &row)
		plain += end + 1
		if row.Role == "user" && row.Content != "" {
			break
		}
	}
	if plain == 0 {
		return errors.New("session has no complete line")
	}
	frame, err := zstdz.CompressFrame(data[plain:])
	if err != nil {
		return err
	}
	if err := safewrite.WriteFile(dst, append(data[:plain:plain], frame...)); err != nil {
		return err
	}
	_ = os.Chtimes(dst, modTime, modTime) // the session list is sorted by it
	return os.Remove(path)
}

// restoreGzipped puts back a session that an earlier version stored as .gz.
// Nothing reads that encoding, so the session was gone for the user.
func restoreGzipped(gzPath string) error {
	path := gzPath[:len(gzPath)-len(".gz")]
	for _, other := range []string{path, path + ".zstd"} {
		if _, err := os.Stat(other); err == nil {
			return fmt.Errorf("%s already exists", other)
		}
	}
	f, err := os.Open(gzPath) // #nosec G304 -- path built from sessionsDir() + directory entry name from os.ReadDir
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(gz)
	if err != nil {
		return err
	}
	if err := safewrite.WriteFile(path, data); err != nil {
		return err
	}
	// The first line of a .jsonl and the whole of a .json hold the time.
	var header struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	if json.NewDecoder(bytes.NewReader(data)).Decode(&header) == nil && !header.UpdatedAt.IsZero() {
		_ = os.Chtimes(path, header.UpdatedAt, header.UpdatedAt)
	}
	return os.Remove(gzPath)
}
