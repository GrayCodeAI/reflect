package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/eventlog/zstdz"
)

const generationMode = "generations"

// UsesGenerationStorage reports whether this invocation uses immutable session generations.
func UsesGenerationStorage() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("REFLECT_SESSION_BACKEND")), generationMode)
}

type generationHeader struct {
	Version int    `json:"version"`
	Number  uint64 `json:"generation"`
	ID      string `json:"id"`
	Codec   string `json:"codec"`
	Digest  string `json:"sha256"`
	Deleted bool   `json:"deleted,omitempty"`
}

type generationState struct {
	session     *Session
	revision    string
	number      uint64
	sourceBytes int64
}

func generationDir(dir, id string) string {
	return filepath.Join(dir, ".generations", idElem(id))
}

func generationName(version int, number uint64) string {
	return fmt.Sprintf("v%d-g%020d.jsonl", version, number)
}

func generationHead(dir, id string) (string, int, uint64, error) {
	root := generationDir(dir, id)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", 0, 0, nil
	}
	if err != nil {
		return "", 0, 0, err
	}
	var selected string
	var version int
	var number uint64
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "v") || !strings.Contains(name, "-g") {
			continue
		}
		v, g, ok := strings.Cut(strings.TrimSuffix(name, ".jsonl"), "-g")
		ver, verErr := strconv.Atoi(strings.TrimPrefix(v, "v"))
		num, numErr := strconv.ParseUint(g, 10, 64)
		if !ok || verErr != nil || numErr != nil || num == 0 || ver <= 0 || name != generationName(ver, num) || !e.Type().IsRegular() {
			return "", 0, 0, fmt.Errorf("invalid session generation artifact %s", filepath.Join(root, name))
		}
		if ver > version || (ver == version && num > number) {
			selected, version, number = filepath.Join(root, name), ver, num
		}
	}
	if version > 1 {
		return "", 0, 0, fmt.Errorf("unsupported session generation format v%d at %s", version, selected)
	}
	return selected, version, number, nil
}

// A generation is two JSON lines. The first checksums the exact stored
// payload bytes. The second is a complete native Session or a Zstandard frame
// encoded as a JSON byte string. A deletion commits a null payload.
func readGeneration(path, id string, number uint64) (generationState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return generationState{}, err
	}
	h, body, ok := bytes.Cut(raw, []byte{'\n'})
	if !ok || len(body) == 0 || body[len(body)-1] != '\n' {
		return generationState{}, fmt.Errorf("incomplete session generation %s", path)
	}
	body = body[:len(body)-1]
	var hdr generationHeader
	if err := json.Unmarshal(h, &hdr); err != nil {
		return generationState{}, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	if hdr.Version != 1 || hdr.Number != number || hdr.ID != id || hdr.Digest != digest || bytes.ContainsRune(body, '\n') {
		return generationState{}, fmt.Errorf("invalid header or digest for session generation %s", path)
	}
	state := generationState{number: number, sourceBytes: int64(len(raw)), revision: fmt.Sprintf("generation:%d:%x", number, sha256.Sum256(raw))}
	if hdr.Deleted {
		if hdr.Codec != "json" || string(body) != "null" {
			return generationState{}, fmt.Errorf("invalid deletion record in %s", path)
		}
		return state, nil
	}
	switch hdr.Codec {
	case "json", "chunks":
	case "zstd", "chunks.zstd":
		var compressed []byte
		if err := json.Unmarshal(body, &compressed); err != nil {
			return generationState{}, err
		}
		body, err = zstdz.DecompressFrame(compressed)
		if err != nil {
			return generationState{}, err
		}
	default:
		return generationState{}, fmt.Errorf("unknown session generation codec %q", hdr.Codec)
	}
	s := &Session{}
	if strings.HasPrefix(hdr.Codec, "chunks") {
		s, err = decodeGenerationChunks(filepath.Dir(path), body)
	} else {
		err = json.Unmarshal(body, s)
	}
	if err != nil {
		return generationState{}, err
	}
	if s.ID != id {
		return generationState{}, fmt.Errorf("session generation ID %q, expected %q", s.ID, id)
	}
	if _, err := eventlog.DecodeWire(s.Events); err != nil {
		return generationState{}, err
	}
	s.generationRevision = state.revision
	state.session = s
	return state, nil
}

// A read-only SQLite connection never imports a file source or initializes a
// new database in the generations backend.
func openExistingSessionDB(ctx context.Context, dir string) (*sql.DB, error) {
	path := filepath.Join(dir, ".segments", "reflect.sqlite")
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(ON)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	var appID, version int
	err = db.QueryRowContext(ctx, "SELECT application_id,user_version FROM pragma_application_id,pragma_user_version").Scan(&appID, &version)
	if err == nil && (appID != 0x52464C54 || version != 1) {
		err = fmt.Errorf("unsupported source SQLite application %x version %d", appID, version)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func loadGenerationState(ctx context.Context, dir, id string) (generationState, error) {
	if err := ctx.Err(); err != nil {
		return generationState{}, err
	}
	head, _, number, err := generationHead(dir, id)
	if err != nil {
		return generationState{}, err
	}
	if head != "" {
		return readGeneration(head, id, number)
	}
	db, err := openExistingSessionDB(ctx, dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return generationState{}, err
	}
	if db != nil {
		defer func() { _ = db.Close() }()
		s, err := loadSQLiteSnapshot(ctx, db, id, true)
		if errors.Is(err, ErrNotFound) {
			return generationState{revision: "sqlite:deleted"}, nil
		}
		if err != nil {
			return generationState{}, err
		}
		if s != nil {
			s.generationRevision = "sqlite:" + s.dbRevision
			return generationState{session: s, revision: s.generationRevision}, nil
		}
	}
	return readMigrationSource(dir, id)
}

func readMigrationSource(dir, id string) (generationState, error) {
	for _, suffix := range []string{".jsonl.zstd", ".jsonl", ".json"} {
		path := filepath.Join(dir, idElem(id)+suffix)
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return generationState{}, err
		}
		var s *Session
		var meta struct {
			Version int `json:"format_version"`
		}
		line, _, _ := bytes.Cut(raw, []byte{'\n'})
		if suffix == ".json" {
			if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte{'{'}) {
				return generationState{}, fmt.Errorf("expected a JSON session object at %s", path)
			}
			line = raw
			s = &Session{}
			err = json.Unmarshal(raw, s)
		} else {
			if err := verifyMigrationJSONL(raw); err != nil {
				return generationState{}, fmt.Errorf("invalid migration source %s: %w", path, err)
			}
			s, err = readJSONL(bytes.NewReader(raw), id, true)
		}
		if err != nil {
			return generationState{}, err
		}
		if err := json.Unmarshal(line, &meta); err != nil {
			return generationState{}, err
		}
		if meta.Version < 0 || meta.Version > SessionFormatVersion {
			return generationState{}, fmt.Errorf("unsupported session source format %d in %s", meta.Version, path)
		}
		if _, err := eventlog.DecodeWire(s.Events); err != nil {
			return generationState{}, err
		}
		s.ID = id
		s.generationRevision = fmt.Sprintf("source:%s:%x", suffix, sha256.Sum256(raw))
		return generationState{session: s, revision: s.generationRevision, sourceBytes: int64(len(raw))}, nil
	}
	return generationState{}, nil
}

// A tolerant interactive load may skip a broken row. Migration refuses such a
// source before treating its projection as a complete, permanent successor.
func verifyMigrationJSONL(raw []byte) error {
	header, rows, _ := bytes.Cut(raw, []byte{'\n'})
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(header, &meta); err != nil || meta == nil {
		return errors.New("invalid JSONL header")
	}
	for len(rows) > 0 {
		if len(rows) >= 4 && binary.LittleEndian.Uint32(rows[:4]) == zstdz.ZstdMagic {
			scan := zstdz.ScanFrames(rows, 0)
			if scan.TornStart != nil || len(scan.Frames) == 0 {
				return errors.New("incomplete or invalid Zstandard frame")
			}
			for _, frame := range scan.Frames {
				batch, err := zstdz.DecompressFrame(rows[frame.Start:frame.End])
				if err != nil {
					return err
				}
				for line := range bytes.SplitSeq(batch, []byte{'\n'}) {
					if err := verifyMigrationRow(line); err != nil {
						return err
					}
				}
			}
			return nil
		}
		line, rest, _ := bytes.Cut(rows, []byte{'\n'})
		if err := verifyMigrationRow(line); err != nil {
			return err
		}
		rows = rest
	}
	return nil
}

func verifyMigrationRow(line []byte) error {
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	if len(line) >= 16*1024*1024 {
		return errors.New("JSONL row exceeds the supported size")
	}
	var row struct {
		Type string `json:"type"`
		Role string `json:"role"`
	}
	if err := json.Unmarshal(line, &row); err != nil {
		return err
	}
	switch {
	case eventlog.IsStorageRecord(row.Type):
		_, err := eventlog.DecodeStorageRecord(line)
		return err
	case eventlog.Type(row.Type).Known():
		var ev eventlog.WireEvent
		return json.Unmarshal(line, &ev)
	case row.Type == "" && row.Role != "":
		var msg Message
		return json.Unmarshal(line, &msg)
	default:
		return fmt.Errorf("unknown JSONL row %q", row.Type)
	}
}

func writeGeneration(ctx context.Context, dir, id string, s *Session, compressed bool, base generationState) error {
	if s != nil && s.generationRevision != "" && s.generationRevision != base.revision {
		return ErrWriteConflict
	}
	if s != nil {
		if _, err := eventlog.DecodeWire(s.Events); err != nil {
			return err
		}
	}
	number := base.number + 1
	if number == 0 {
		return errors.New("session generation number overflow")
	}
	root := generationDir(dir, id)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	var payload []byte
	var err error
	codec := "json"
	var parts string
	var published bool
	if s != nil && (len(s.Messages) > 0 || len(s.Events) > 0) {
		// A fork carries its parent's chunk directory. An ordinary new
		// snapshot can reuse the preceding revision of its own history.
		source := s.generationChunksDir
		if source == "" && base.session != nil {
			source = base.session.generationChunksDir
		}
		payload, parts, err = stageGenerationChunks(root, s, source)
		if err != nil {
			return err
		}
		defer func() {
			if !published {
				_ = os.RemoveAll(parts)
			}
		}()
		codec = "chunks"
	} else {
		payload, err = json.Marshal(s)
		if err != nil {
			return err
		}
	}
	if compressed && s != nil {
		frame, err := zstdz.CompressFrame(payload)
		if err != nil {
			return err
		}
		payload, err = json.Marshal(frame)
		if err != nil {
			return err
		}
		if codec == "chunks" {
			codec = "chunks.zstd"
		} else {
			codec = "zstd"
		}
	}
	hdr := generationHeader{Version: 1, Number: number, ID: id, Codec: codec, Digest: fmt.Sprintf("%x", sha256.Sum256(payload)), Deleted: s == nil}
	f, err := os.CreateTemp(root, ".stage-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	defer func() { _ = f.Close() }()
	if err := json.NewEncoder(f).Encode(hdr); err != nil {
		return err
	}
	if _, err := f.Write(payload); err != nil {
		return err
	}
	if _, err := f.Write([]byte{'\n'}); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	verified, err := readGeneration(f.Name(), id, number)
	if err != nil {
		return err
	}
	current, err := loadGenerationState(ctx, dir, id)
	if err != nil {
		return err
	}
	if current.revision != base.revision {
		return ErrWriteConflict
	}
	target := filepath.Join(root, generationName(1, number))
	published, err = publishGeneration(f.Name(), target, base.number == 0)
	if published && s != nil {
		s.generationRevision = verified.revision
		s.generationChunksDir = parts
	}
	if errors.Is(err, os.ErrExist) {
		return ErrWriteConflict
	}
	return err
}

func generationEntries(ctx context.Context, dir string) (map[string]Entry, error) {
	stored := make(map[string]Entry)
	db, err := openExistingSessionDB(ctx, dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if db != nil {
		defer func() { _ = db.Close() }()
		stored, err = sqliteEntries(ctx, db)
		if err != nil {
			return nil, err
		}
		for id, e := range stored {
			e.Revision = "sqlite:" + e.Revision
			stored[id] = e
		}
	}
	children, err := os.ReadDir(filepath.Join(dir, ".generations"))
	if errors.Is(err, os.ErrNotExist) {
		return stored, nil
	}
	if err != nil {
		return nil, err
	}
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := child.Name()
		if !child.IsDir() || !ValidID(id) {
			continue
		}
		head, _, num, err := generationHead(dir, id)
		if err != nil {
			return nil, err
		}
		if head == "" {
			continue
		}
		st, err := readGeneration(head, id, num)
		if err != nil {
			return nil, err
		}
		e := Entry{ID: id, Revision: st.revision, Deleted: st.session == nil}
		if s := st.session; s != nil {
			e.UpdatedAt = s.UpdatedAt
			e.Model, e.CWD, e.Name = s.Model, s.CWD, s.Name
			e.Space = s.Space
			e.ParentSessionID = s.ParentSessionID
			e.Preview = sessionPreview(s.Messages)
		}
		stored[id] = e
	}
	return stored, nil
}

// MigrateGeneration explicitly verifies and publishes an imported source once.
// A read, including a list or index refresh, never calls this operation.
func MigrateGeneration(ctx context.Context, dir, id string, allowLarge bool) (MigrateResult, error) {
	if err := ValidateID(id); err != nil {
		return MigrateResult{}, err
	}
	base, err := loadGenerationState(ctx, dir, id)
	if err != nil {
		return MigrateResult{}, err
	}
	if base.session == nil {
		return MigrateResult{}, ErrNotFound
	}
	raw, err := json.Marshal(base.session)
	if err != nil {
		return MigrateResult{}, err
	}
	size := max(base.sourceBytes, int64(len(raw)))
	if !allowLarge && size > largeSessionBytes {
		return MigrateResult{}, fmt.Errorf("session %s is oversized; --allow-large is required", id)
	}
	res := MigrateResult{ID: id, ToVersion: 1, SizeBytes: size}
	if base.number > 0 {
		res.FromVersion = 1
		return res, nil
	}
	if err := writeGeneration(ctx, dir, id, base.session, false, base); err != nil {
		return MigrateResult{}, err
	}
	return res, nil
}
