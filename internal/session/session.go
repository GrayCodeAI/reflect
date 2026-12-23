package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/eventlog/zstdz"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
	contracts "github.com/GrayCodeAI/relay/tools"
	"github.com/klauspost/compress/zstd"
)

// Message is a persisted conversation message.
type Message struct {
	Role         string                 `json:"role"`
	Content      string                 `json:"content,omitempty"`
	Thinking     string                 `json:"thinking,omitempty"`
	ContentParts []types.ContentPart    `json:"content_parts,omitempty"`
	Images       []string               `json:"images,omitempty"`
	ToolUse      []contracts.ToolCall   `json:"tool_use,omitempty"`
	ToolResults  []contracts.ToolResult `json:"tool_results,omitempty"`
}

// SessionFormatVersion is the JSONL schema revision persisted by Save. Version 0 is
// the historical meta + message-lines shape; version 1 additionally writes the
// append-only event spine as event lines after the messages so the durable record
// carries the "model-visible ⟺ logged" facts. Version 0 remains byte-compatible.
const SessionFormatVersion = 1

// ToolCall is an alias to the shared ToolCall type for persistence.
type ToolCall = contracts.ToolCall

// ToolResult is an alias to the shared ToolResult type for persistence.
type ToolResult = contracts.ToolResult

// Spend is what a session has used so far, together with its helpers. Sessions
// from before a field existed have a zero there, which means unknown.
type Spend struct {
	SpentUSD float64 `json:"spent_usd,omitempty"`
	// Unpriced means that a model without a known price was used. SpentUSD
	// is an estimate then.
	Unpriced         bool `json:"unpriced,omitempty"`
	PromptTokens     int  `json:"prompt_tokens,omitempty"`
	CompletionTokens int  `json:"completion_tokens,omitempty"`
	CacheReadTokens  int  `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int  `json:"cache_write_tokens,omitempty"`
}

// Max returns the larger value of each field: what a session has used never
// becomes less.
func (s Spend) Max(o Spend) Spend {
	return Spend{
		SpentUSD:         max(s.SpentUSD, o.SpentUSD),
		Unpriced:         s.Unpriced || o.Unpriced,
		PromptTokens:     max(s.PromptTokens, o.PromptTokens),
		CompletionTokens: max(s.CompletionTokens, o.CompletionTokens),
		CacheReadTokens:  max(s.CacheReadTokens, o.CacheReadTokens),
		CacheWriteTokens: max(s.CacheWriteTokens, o.CacheWriteTokens),
	}
}

// Session is a persisted conversation.
type Session struct {
	dbRevision          string
	generationRevision  string
	generationChunksDir string
	ID                  string `json:"id"`
	ParentSessionID     string `json:"parent_session_id,omitempty"`
	DelegationDepth     int    `json:"delegation_depth,omitempty"`
	Model               string `json:"model"`
	Provider            string `json:"provider"`
	// ModelChosen means the user chose Provider and Model for this session.
	// Otherwise it follows the configured model when it is opened again.
	ModelChosen bool   `json:"model_chosen,omitempty"`
	Agent       string `json:"agent,omitempty"`
	WorkMode    string `json:"work_mode,omitempty"`
	Spend
	RemoteWorkspace *WorkspaceIdentity `json:"remote_workspace,omitempty"`
	CWD             string             `json:"cwd,omitempty"`
	Name            string             `json:"name,omitempty"`
	// BranchSummary is a deterministic one-line summary recorded when this
	// session was forked/cloned from a parent (G10). Additive and
	// omitempty: sessions written before it existed load with it empty.
	BranchSummary string `json:"branch_summary,omitempty"`
	// Space is a local named group label (G43 "Session Spaces"). Additive
	// and omitempty: empty means ungrouped, preserving prior behaviour.
	Space    string    `json:"space,omitempty"`
	Messages []Message `json:"messages"`
	// Events carries the append-only event spine for version-1 sessions. Version-0
	// sessions leave it unset and keep the byte-compatible messages-only shape.
	Events    []eventlog.WireEvent `json:"events,omitempty"`
	CreatedAt time.Time            `json:"created_at"`
	UpdatedAt time.Time            `json:"updated_at"`
	// Fence is a monotonically increasing writer token (optional). When set, a
	// remote owner must present an equal-or-newer fence to write; it is advisory
	// metadata for single-owner remote sessions and is backward-compatible with
	// sessions that never set it.
	Fence string `json:"fence,omitempty"`
}

// ErrNotFound identifies a missing durable session without conflating it with
// corruption or I/O failures in one of the supported on-disk formats.
var ErrNotFound = errors.New("session not found")

func sessionsDir() string {
	return storage.SessionsDir()
}

func legacyPathFor(id string) string {
	return filepath.Join(sessionsDir(), idElem(id)+".json")
}

func jsonlPathFor(id string) string {
	return filepath.Join(sessionsDir(), idElem(id)+".jsonl")
}

// Save persists a session to disk atomically.
// Writes to a temp file first, then renames — a crash at any point
// leaves either the old valid file or the new valid file, never a partial write.
// When zstd compression is enabled, the JSONL body is written as concatenated
// independently-decodable Zstandard frames (one per event batch), ported from
// DSH's session-persistence-jsonl compression layer.
func Save(s *Session) error {
	return saveWithCompression(s, false)
}

func prepareSessionForSave(s *Session) error {
	if s == nil {
		return fmt.Errorf("session is required")
	}
	if err := ValidateID(s.ID); err != nil {
		return err
	}
	if s.CWD == "" {
		if cwd, err := os.Getwd(); err == nil {
			if abs, err := filepath.Abs(cwd); err == nil {
				s.CWD = abs
			} else {
				s.CWD = cwd
			}
		}
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now()
	}
	s.UpdatedAt = time.Now()
	return nil
}

// saveWithCompression is the implementation of Save, with an optional zstd
// compression parameter. When compress is true, the event spine is written as
// concatenated independently-decodable Zstandard frames (ported from DSH's
// session-persistence-jsonl/src/zstd.ts).
func saveWithCompression(s *Session, compress bool) error {
	if err := prepareSessionForSave(s); err != nil {
		return err
	}
	dir := sessionsDir()
	if UsesGenerationStorage() {
		ctx := context.Background()
		base, err := loadGenerationState(ctx, dir, s.ID)
		if err != nil {
			return err
		}
		return writeGeneration(ctx, dir, s.ID, s, compress, base)
	}
	sqlite, err := SQLiteEnabled()
	if err != nil {
		return err
	}
	if sqlite {
		ctx := context.Background()
		db, err := openSessionDB(ctx, dir)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		return sqliteSave(ctx, db, s, false)
	}
	return writeJSONLSession(s, dir, compress)
}

func writeJSONLSession(s *Session, dir string, compress bool) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create sessions directory: %w", err)
	}

	// A normal save of an existing compressed session must update the file
	// Load will choose. New sessions retain their requested encoding.
	if !compress {
		if _, err := os.Stat(jsonlPathForCompressed(s.ID, true)); err == nil {
			compress = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	target := jsonlPathForCompressed(s.ID, compress)
	f, err := os.CreateTemp(dir, filepath.Base(target)+".tmp.*")
	if err != nil {
		return fmt.Errorf("create temp session file: %w", err)
	}
	tmp := f.Name()

	w := bufio.NewWriter(f)

	// Write session metadata as first line
	meta := map[string]interface{}{
		"type":       "session_meta",
		"id":         s.ID,
		"model":      s.Model,
		"provider":   s.Provider,
		"agent":      s.Agent,
		"cwd":        s.CWD,
		"name":       s.Name,
		"created_at": s.CreatedAt.Format(time.RFC3339),
		"updated_at": s.UpdatedAt.Format(time.RFC3339),
	}
	if s.RemoteWorkspace != nil {
		meta["remote_workspace"] = s.RemoteWorkspace
	}
	if s.SpentUSD > 0 {
		meta["spent_usd"] = s.SpentUSD
	}
	if s.Unpriced {
		meta["unpriced"] = true
	}
	if s.PromptTokens > 0 {
		meta["prompt_tokens"] = s.PromptTokens
	}
	if s.CompletionTokens > 0 {
		meta["completion_tokens"] = s.CompletionTokens
	}
	if s.CacheReadTokens > 0 {
		meta["cache_read_tokens"] = s.CacheReadTokens
	}
	if s.CacheWriteTokens > 0 {
		meta["cache_write_tokens"] = s.CacheWriteTokens
	}
	if s.WorkMode != "" {
		meta["work_mode"] = s.WorkMode
	}
	if s.ModelChosen {
		meta["model_chosen"] = true
	}
	if s.ParentSessionID != "" {
		meta["parent_session_id"] = s.ParentSessionID
		meta["parent_session"] = s.ParentSessionID
	}
	if s.BranchSummary != "" {
		meta["branch_summary"] = s.BranchSummary
	}
	if s.Space != "" {
		meta["space"] = s.Space
	}
	if s.DelegationDepth > 0 {
		meta["delegation_depth"] = s.DelegationDepth
	}
	if len(s.Events) > 0 {
		meta["format_version"] = SessionFormatVersion
	}
	if s.Fence != "" {
		meta["fence"] = s.Fence
	}
	metaData, err := json.Marshal(meta)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("marshal session meta: %w", err)
	}
	if _, err := w.Write(metaData); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write session meta: %w", err)
	}
	if err := w.WriteByte('\n'); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write newline: %w", err)
	}

	// Write each message as a JSON line
	for _, msg := range s.Messages {
		msgData, err := json.Marshal(msg)
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("marshal message: %w", err)
		}
		if _, err := w.Write(msgData); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("write message: %w", err)
		}
		if err := w.WriteByte('\n'); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("write newline: %w", err)
		}
	}

	// Write events as JSONL lines, applying chunk-packing compression to runs
	// of assistant.chunk events (ported from DeepSeek Harness chunk-rows.ts).
	// Each StorageRecord is either a verbatim event or a packed text-chunks
	// row; DecodeStorageRecord expands rows back on load. Version-0 sessions
	// carry no extra lines.
	records := eventlog.PackChunkRuns(s.Events)

	if compress {
		// DSH parity: write the event spine as a single zstd frame for
		// independently-checkable compression. Meta + messages stay plaintext.
		var buf bytes.Buffer
		for _, rec := range records {
			var evData []byte
			if rec.ChunkRow != nil {
				evData, err = json.Marshal(rec.ChunkRow)
			} else {
				evData, err = json.Marshal(rec.Event)
			}
			if err != nil {
				_ = f.Close()
				_ = os.Remove(tmp)
				return fmt.Errorf("marshal event: %w", err)
			}
			buf.Write(evData)
			buf.WriteByte('\n')
		}
		compressed, cerr := zstdz.CompressFrame(buf.Bytes())
		if cerr != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("compress events: %w", cerr)
		}
		if _, err := w.Write(compressed); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("write compressed events: %w", err)
		}
	} else {
		for _, rec := range records {
			var evData []byte
			if rec.ChunkRow != nil {
				evData, err = json.Marshal(rec.ChunkRow)
			} else {
				evData, err = json.Marshal(rec.Event)
			}
			if err != nil {
				_ = f.Close()
				_ = os.Remove(tmp)
				return fmt.Errorf("marshal event: %w", err)
			}
			if _, err := w.Write(evData); err != nil {
				_ = f.Close()
				_ = os.Remove(tmp)
				return fmt.Errorf("write event: %w", err)
			}
			if err := w.WriteByte('\n'); err != nil {
				_ = f.Close()
				_ = os.Remove(tmp)
				return fmt.Errorf("write newline: %w", err)
			}
		}
	}

	if err := w.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("flush session: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync session: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close session file: %w", err)
	}

	// Atomic rename: either old file or new file, never partial
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("atomic rename: %w", err)
	}

	return nil
}

// WAL (Write-Ahead Log) appends messages incrementally for crash recovery.
// Each message is appended immediately — if reflect crashes, the WAL has everything.
type WAL struct {
	mu   sync.Mutex
	f    *os.File
	path string
	id   string
}

// NewWAL creates or opens a write-ahead log for a session.
func NewWAL(sessionID string) (*WAL, error) {
	if err := ValidateID(sessionID); err != nil {
		return nil, err
	}
	dir := sessionsDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}

	path := filepath.Join(dir, idElem(sessionID)+".wal")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- path built from sessionsDir()+session ID, internal session store
	if err != nil {
		return nil, fmt.Errorf("opening WAL: %w", err)
	}

	return &WAL{f: f, path: path, id: sessionID}, nil
}

// Append writes a message to the WAL immediately. This is crash-safe:
// even if the process dies right after, the message is on disk.
func (w *WAL) Append(msg Message) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	if _, err := w.f.Write(data); err != nil {
		return err
	}
	return w.f.Sync()
}

// AppendMeta writes session metadata to the WAL.
func (w *WAL) AppendMeta(model, provider, cwd string) error {
	return w.AppendMetaWithFence(model, provider, cwd, "")
}

// AppendMetaWithFence writes session metadata to the WAL, including an optional
// writer fence token for single-owner remote sessions.
func (w *WAL) AppendMetaWithFence(model, provider, cwd, fence string) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	meta := map[string]interface{}{
		"type":       "session_meta",
		"id":         w.id,
		"model":      model,
		"provider":   provider,
		"cwd":        cwd,
		"created_at": time.Now().Format(time.RFC3339),
	}
	if fence != "" {
		meta["fence"] = fence
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marshal meta: %w", err)
	}
	data = append(data, '\n')

	if _, err := w.f.Write(data); err != nil {
		return err
	}
	return w.f.Sync()
}

// Close closes the WAL file.
func (w *WAL) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.Close()
}

// Remove deletes the WAL file (called after successful Save).
func (w *WAL) Remove() error {
	_ = w.Close()
	return os.Remove(w.path)
}

// RecoverFromWAL rebuilds a session that was not saved before its process died:
// the messages of the session file, if there is one, followed by those only the
// WAL holds. Returns nil if no WAL exists.
func RecoverFromWAL(sessionID string) (*Session, error) {
	if err := ValidateID(sessionID); err != nil {
		return nil, err
	}
	meta, messages, err := readWAL(filepath.Join(sessionsDir(), sessionID+".wal"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // no WAL, nothing to recover
		}
		return nil, fmt.Errorf("open recovery WAL %s: %w", sessionID, err)
	}
	if len(messages) == 0 {
		return nil, nil
	}

	s, err := Load(sessionID)
	if errors.Is(err, ErrNotFound) {
		s = &Session{ID: sessionID, Model: asString(meta["model"]), Provider: asString(meta["provider"]), CWD: asString(meta["cwd"]), Fence: asString(meta["fence"])}
		s.CreatedAt, _ = time.Parse(time.RFC3339, asString(meta["created_at"]))
	} else if err != nil {
		return nil, err
	}
	s.Messages = append(s.Messages, unsavedMessages(s.Messages, messages)...)
	s.UpdatedAt = time.Now()
	return s, nil
}

// readWAL returns the header and the messages of a WAL. One that was reopened
// after a save may have no header, and one that was reopened after a crash may
// have several. A line the crash cut short is skipped.
func readWAL(path string) (meta map[string]any, messages []Message, err error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path built from sessionsDir()+session ID, internal session store
	if err != nil {
		return nil, nil, err
	}
	for line := range bytes.Lines(data) {
		var record struct {
			Type string `json:"type"`
			Message
		}
		switch err := json.Unmarshal(line, &record); {
		case err != nil:
			slog.Warn("session: skipped corrupted WAL line", "wal", path, "err", err)
		case record.Type == "session_meta":
			_ = json.Unmarshal(line, &meta)
		case record.Role != "":
			messages = append(messages, record.Message)
		}
	}
	return meta, messages, nil
}

// unsavedMessages returns the WAL messages the session file lacks. A save that
// finishes while the next prompt is being sent leaves the turns it holds in the
// WAL. Only a turn found there in full counts as saved: a repeated message does
// less harm than a lost one.
func unsavedMessages(saved, wal []Message) []Message {
	end := len(wal)
	for i := len(wal) - 1; i >= 0; i-- {
		if !isPrompt(wal[i]) {
			continue
		}
		if holdsTurn(saved, wal[i:end]) {
			return wal[end:]
		}
		end = i
	}
	return wal
}

func isPrompt(msg Message) bool {
	return msg.Role == "user" && len(msg.ToolResults) == 0
}

// holdsTurn reports whether messages contain turn, which starts at its prompt.
func holdsTurn(messages, turn []Message) bool {
	outcomes := func(messages []Message) map[string]bool {
		found := make(map[string]bool)
		for _, msg := range messages {
			if msg.Role == "assistant" && strings.TrimSpace(msg.Content) != "" {
				found[msg.Content] = true
			}
			for _, result := range msg.ToolResults {
				found[result.ToolUseID+"\n"+result.Content] = true
			}
		}
		return found
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if !isPrompt(messages[i]) || messages[i].Content != turn[0].Content {
			continue
		}
		saved, recorded := outcomes(messages[i+1:]), outcomes(turn[1:])
		for outcome := range recorded {
			if !saved[outcome] {
				return false
			}
		}
		return len(recorded) > 0
	}
	return false
}

// CheckForRecovery looks for any WAL files and offers recovery.
// Returns session IDs that have WAL files.
func CheckForRecovery() []string {
	dir := sessionsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var ids []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".wal" {
			id := e.Name()[:len(e.Name())-4]
			if ValidID(id) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// Load reads a session from disk, supporting both JSONL and legacy JSON formats.
func Load(id string) (*Session, error) {
	return LoadFromDir(sessionsDir(), id)
}

// LoadFromDir loads a session from dir with the same encoding precedence as Load.
func LoadFromDir(dir, id string) (*Session, error) {
	return LoadFromDirContext(context.Background(), dir, id)
}

// LoadFromDirContext allows a session lookup or SQLite import to be canceled.
func LoadFromDirContext(ctx context.Context, dir, id string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	if UsesGenerationStorage() {
		state, err := loadGenerationState(ctx, dir, id)
		if err != nil {
			return nil, err
		}
		if state.session == nil {
			return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
		}
		return state.session, nil
	}
	sqlite, err := SQLiteEnabled()
	if err != nil {
		return nil, err
	}
	if sqlite {
		return loadSQLite(ctx, dir, id)
	}
	return loadFileSession(dir, id)
}

func loadFileSession(dir, id string) (*Session, error) {
	path := filepath.Join(dir, idElem(id)+".jsonl")
	if _, err := os.Stat(path + ".zstd"); err == nil {
		path += ".zstd"
	}
	s, jsonlErr := loadJSONLFile(path, id)
	if jsonlErr == nil {
		return s, nil
	}
	s, legacyErr := loadLegacyJSONFile(filepath.Join(dir, idElem(id)+".json"))
	if legacyErr == nil {
		return s, nil
	}
	if errors.Is(jsonlErr, os.ErrNotExist) && errors.Is(legacyErr, os.ErrNotExist) {
		return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	return nil, fmt.Errorf("load session %s: %w", id, errors.Join(jsonlErr, legacyErr))
}

// scanJSONLLines reads a JSONL session file tolerantly: lines larger than the
// per-line cap are drained+logged and skipped (the prior 1MB bufio.Scanner
// cap bricked the whole load on a single oversized line — LOW finding), and
// JSON-corrupt lines are logged+skipped rather than failing the load. The
// first non-empty line is decoded into meta. Message lines carry a role and
// become Session.Messages; version-1 event lines (type in the eventlog
// vocabulary) become Session.Events.
func scanJSONLLines(r io.Reader, logID string) (meta map[string]any, messages []Message, events []eventlog.WireEvent, err error) {
	const maxLine = 16 * 1024 * 1024
	reader := bufio.NewReaderSize(r, maxLine)
	flushOversize := func() {
		_, _ = reader.ReadString('\n') // drain the remainder of an oversize line
	}
	lineNo := 0
	firstLine := true
	var decoder *zstd.Decoder
	for {
		if !firstLine && decoder == nil && startsZstdFrame(reader) {
			// Older SaveWithZstd versions wrote the same mixed stream under
			// .jsonl. Detect the frame in the data, independent of the suffix.
			decoder, err = completeFramesReader(reader)
			if err != nil {
				return nil, nil, nil, err
			}
			defer decoder.Close()
			reader.Reset(decoder)
		}
		line, lpErr := reader.ReadSlice('\n')
		isPrefix := errors.Is(lpErr, bufio.ErrBufferFull)
		if isPrefix {
			flushOversize()
			lineNo++
			slog.Warn("session: skipped oversize line", "session", logID, "line", lineNo, "max", maxLine)
			firstLine = false
			continue
		}
		if lpErr != nil && !(errors.Is(lpErr, io.EOF) && len(line) > 0) {
			if errors.Is(lpErr, io.EOF) {
				break
			}
			return nil, nil, nil, lpErr
		}
		lineNo++
		raw := bytes.TrimRight(line, "\r\n")
		if len(bytes.TrimSpace(raw)) == 0 {
			if errors.Is(lpErr, io.EOF) {
				break
			}
			continue
		}
		if firstLine {
			firstLine = false
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err == nil {
				meta = m
			} else {
				// First non-empty line is not valid JSON — the session file is
				// corrupt, not merely empty. Surface this as a load error
				// (distinct from ErrNotFound) so callers report a 500, not 404.
				return nil, nil, nil, fmt.Errorf("session %s: parse meta line %d: %w", logID, lineNo, err)
			}
			if errors.Is(lpErr, io.EOF) {
				break
			}
			continue
		}
		// Version-1 event lines carry a "type" in the eventlog vocabulary.
		// Distinguish them from message lines before falling through to Message.
		var kind struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(raw, &kind)
		// A chunk-packing storage row uses a bare tag (text-chunks) that is
		// NOT in the eventlog Type vocabulary. Expand it into individual events.
		if eventlog.IsStorageRecord(kind.Type) {
			decoded, derr := eventlog.DecodeStorageRecord(raw)
			if derr != nil {
				slog.Warn("session: skipped corrupted chunk row", "session", logID, "line", lineNo, "err", derr)
			} else {
				events = append(events, decoded...)
			}
			if errors.Is(lpErr, io.EOF) {
				break
			}
			continue
		}
		// Version-1 event lines carry a "type" in the eventlog vocabulary.
		// Distinguish them from message lines before falling through to Message.
		if eventlog.Type(kind.Type).Known() {
			var ev eventlog.WireEvent
			if jerr := json.Unmarshal(raw, &ev); jerr != nil {
				slog.Warn("session: skipped corrupted event line", "session", logID, "line", lineNo, "err", jerr)
			} else {
				events = append(events, ev)
			}
			if errors.Is(lpErr, io.EOF) {
				break
			}
			continue
		}
		var msg Message
		if jerr := json.Unmarshal(raw, &msg); jerr != nil {
			slog.Warn("session: skipped corrupted line", "session", logID, "line", lineNo, "err", jerr)
			if errors.Is(lpErr, io.EOF) {
				break
			}
			continue
		}
		messages = append(messages, msg)
		if errors.Is(lpErr, io.EOF) {
			break
		}
	}
	return meta, messages, events, nil
}

func startsZstdFrame(reader *bufio.Reader) bool {
	magic, _ := reader.Peek(4)
	return len(magic) == 4 && binary.LittleEndian.Uint32(magic) == zstdz.ZstdMagic
}

// completeFramesReader retains complete event batches if the last append was
// interrupted. The decoder checks the checksums as scanJSONLLines reads it.
func completeFramesReader(r io.Reader) (*zstd.Decoder, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	scan := zstdz.ScanFrames(data, 0)
	end := 0
	if n := len(scan.Frames); n > 0 {
		end = scan.Frames[n-1].End
	}
	return zstd.NewReader(bytes.NewReader(data[:end]), zstd.WithDecoderConcurrency(1))
}

func loadJSONLFile(path, id string) (*Session, error) {
	return readJSONLFile(path, id, true)
}

func readJSONLFile(path, id string, validate bool) (*Session, error) {
	f, err := os.Open(path) // #nosec G304 -- path built from sessionsDir()+session ID, internal session store
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	return readJSONL(f, id, validate)
}

func readJSONL(r io.Reader, id string, validate bool) (*Session, error) {
	meta, messages, events, err := scanJSONLLines(r, id)
	if err != nil {
		return nil, fmt.Errorf("read session %s: %w", id, err)
	}
	var s Session
	s.ID = id
	s.Messages = messages
	// Fail loud on a version-1 event spine that does not validate, so a record
	// the build cannot project is never trusted or silently rewritten.
	s.Events = events
	if validate && len(events) > 0 {
		decoded, derr := eventlog.DecodeWire(events)
		if derr != nil {
			return nil, fmt.Errorf("read session %s: %w", id, derr)
		}
		// Relational validation is best-effort: structural validity is the
		// hard gate (DecodeWire above); relational violations are warnings
		// so legacy logs with incomplete turn/step metadata still load.
		if rerr := eventlog.ValidateRelations(decoded); rerr != nil {
			slog.Warn("session: relational invariant violation", "session", id, "err", rerr)
		}
	}
	if meta != nil {
		// Fail loud on a future format_version (G08): the generations and
		// eventlog paths already refuse foreign versions; the plain JSONL
		// path must not silently misread a newer file. Missing = v0.
		if fv, ok := meta["format_version"].(float64); ok && fv > float64(SessionFormatVersion) {
			return nil, fmt.Errorf("session %s: unsupported format_version %d (this build reads <= %d): %w", id, int(fv), SessionFormatVersion, eventlog.ErrForeignFormatVersion)
		}
		s.Model = asString(meta["model"])
		s.Provider = asString(meta["provider"])
		s.Agent = asString(meta["agent"])
		s.CWD = asString(meta["cwd"])
		s.BranchSummary = asString(meta["branch_summary"])
		s.Space = asString(meta["space"])
		if err := s.readWorkspace(meta); err != nil {
			return nil, err
		}
		s.WorkMode = asString(meta["work_mode"])
		s.ModelChosen, _ = meta["model_chosen"].(bool)
		s.SpentUSD, _ = meta["spent_usd"].(float64)
		s.Unpriced, _ = meta["unpriced"].(bool)
		s.PromptTokens, s.CompletionTokens, s.CacheReadTokens, s.CacheWriteTokens = readTokenSplits(meta)
		s.Name = asString(meta["name"])
		if p := asString(meta["parent_session_id"]); p != "" {
			s.ParentSessionID = p
		} else if p := asString(meta["parent_session"]); p != "" {
			s.ParentSessionID = p
		}
		if d, ok := meta["delegation_depth"].(float64); ok {
			s.DelegationDepth = int(d)
		} else if d, ok := meta["delegation_depth"].(int); ok {
			s.DelegationDepth = d
		}
		if v, ok := meta["created_at"].(string); ok {
			s.CreatedAt, _ = time.Parse(time.RFC3339, v)
		}
		if v, ok := meta["updated_at"].(string); ok {
			s.UpdatedAt, _ = time.Parse(time.RFC3339, v)
		}
		s.Fence = asString(meta["fence"])
	}
	if len(s.Messages) == 0 && meta == nil {
		return nil, ErrNotFound
	}
	return &s, nil
}

// readTokenSplits extracts the persisted token counters from session
// meta (additive keys beside spent_usd). Older sessions without the
// keys read as zero.
func readTokenSplits(meta map[string]any) (prompt, completion, cacheRead, cacheWrite int) {
	return metaTokenCount(meta, "prompt_tokens"),
		metaTokenCount(meta, "completion_tokens"),
		metaTokenCount(meta, "cache_read_tokens"),
		metaTokenCount(meta, "cache_write_tokens")
}

// metaTokenCount reads one integer counter from JSON-decoded meta
// (numbers decode as float64; tolerate int spellings from hand-written
// fixtures, mirroring the delegation_depth handling in the loaders).
func metaTokenCount(meta map[string]any, key string) int {
	switch v := meta[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	}
	return 0
}

// asString safely extracts a string value from a JSON-decoded map.
func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func loadLegacyJSON(id string) (*Session, error) {
	return loadLegacyJSONFile(legacyPathFor(id))
}

func loadLegacyJSONFile(path string) (*Session, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path built from sessionsDir()+session ID, internal session store
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Entry is a summary of a saved session for listing.
type Entry struct {
	ParentSessionID string
	Revision        string
	Deleted         bool
	ID              string
	Name            string
	Space           string
	Preview         string
	CWD             string
	Model           string
	ExportPath      string
	UpdatedAt       time.Time
}

// PendingApprovalsSuffix names the file beside a session that has the
// permission requests nobody has answered yet.
const PendingApprovalsSuffix = ".pending-approvals.json"

// IDFromFilename extracts the session ID from a canonical or legacy artifact name.
func IDFromFilename(name string) (string, bool) {
	if strings.HasSuffix(name, PendingApprovalsSuffix) {
		return "", false
	}
	for _, suffix := range []string{".jsonl.zstd", ".jsonl", ".json"} {
		if id, found := strings.CutSuffix(name, suffix); found {
			return id, ValidID(id)
		}
	}
	return "", false
}

// ReadDir sorts by name, so a preferred encoding (.jsonl.zstd, then .jsonl)
// follows its fallback for the same ID.
func preferredSessionFiles(entries []os.DirEntry) map[string]os.DirEntry {
	files := make(map[string]os.DirEntry)
	for _, e := range entries {
		if id, ok := IDFromFilename(e.Name()); ok && !e.IsDir() {
			files[id] = e
		}
	}
	return files
}

// List returns all saved sessions, newest first.
// Uses file modification time for sorting to avoid loading all sessions.
func List() ([]Entry, error) {
	return listFromDir(sessionsDir())
}

func listFromDir(dir string) ([]Entry, error) {
	stored, err := StoredInventory(context.Background(), dir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var out []Entry
	for _, e := range stored {
		if !e.Deleted {
			out = append(out, e)
		}
	}
	for id, e := range preferredSessionFiles(entries) {
		if _, found := stored[id]; found {
			continue
		}
		// Use file info for timestamp (fast, no parsing needed)
		info, err := e.Info()
		if err != nil {
			continue
		}

		path := filepath.Join(dir, e.Name())
		summary := fileSummary(path)
		summary.ID, summary.ExportPath, summary.UpdatedAt = id, path, info.ModTime()
		out = append(out, summary)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

// Label returns the saved title, falling back to the first user message.
func (e Entry) Label() string {
	if e.Name != "" {
		return e.Name
	}
	return e.Preview
}

func previewText(text string) string {
	runes := []rune(text)
	if len(runes) > 80 {
		return string(runes[:80]) + "..."
	}
	return text
}

func sessionPreview(messages []Message) string {
	for _, msg := range messages {
		if msg.Role == "user" && msg.Content != "" {
			return previewText(msg.Content)
		}
	}
	return ""
}

func fileSummary(path string) Entry {
	var summary Entry
	if strings.HasSuffix(path, ".json") {
		if s, err := loadLegacyJSONFile(path); err == nil {
			summary.Name, summary.Model, summary.CWD = s.Name, s.Model, s.CWD
			summary.Space = s.Space
			summary.ParentSessionID = s.ParentSessionID
			summary.Preview = sessionPreview(s.Messages)
		}
		return summary
	}

	f, err := os.Open(path) // #nosec G304 -- discovered by listing the session directory
	if err != nil {
		return summary
	}
	defer func() { _ = f.Close() }()

	// Both JSONL encodings leave metadata and messages in plaintext before
	// the event journal. Bound the read for sessions with no early user text.
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for i := 0; i < 10 && scanner.Scan(); i++ {
		var row struct {
			Name, CWD, Model, Role, Content string
			Space                           string `json:"space"`
			ParentSessionID                 string `json:"parent_session_id"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			break
		}
		if i == 0 {
			summary.Name, summary.CWD, summary.Model = row.Name, row.CWD, row.Model
			summary.Space = row.Space
			summary.ParentSessionID = row.ParentSessionID
		}
		if row.Role == "user" && row.Content != "" {
			summary.Preview = previewText(row.Content)
			break
		}
	}
	return summary
}

// LoadLatestForCWD returns the newest saved session for cwd.
func LoadLatestForCWD(cwd string) (*Session, error) {
	return LoadLatestForWorkspace(cwd, nil)
}

// LoadLatestForWorkspace finds the newest conversation for this local directory or verified remote checkout.
func LoadLatestForWorkspace(cwd string, remote *WorkspaceIdentity) (*Session, error) {
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	sqlite, err := SQLiteEnabled()
	if err != nil {
		return nil, err
	}
	if sqlite || UsesGenerationStorage() {
		entries, err := List()
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if remote != nil || e.CWD == cwd || e.CWD == "" {
				s, err := Load(e.ID)
				if err == nil && (remote != nil || s.CWD == cwd || s.CWD == "") && s.CheckWorkspace(remote) == nil {
					return s, nil
				}
			}
		}
		return nil, fmt.Errorf("no saved session for %s", cwd)
	}

	// Scan files by modification time without loading all sessions
	dir := sessionsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	type candidate struct {
		id   string
		time time.Time
	}
	var candidates []candidate

	for id, e := range preferredSessionFiles(entries) {
		info, err := e.Info()
		if err != nil {
			continue
		}
		candidates = append(candidates, candidate{id: id, time: info.ModTime()})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].time.Equal(candidates[j].time) {
			return candidates[i].id < candidates[j].id
		}
		return candidates[i].time.After(candidates[j].time)
	})

	// Check most recent sessions until we find one matching CWD
	for _, c := range candidates {
		s, err := Load(c.id)
		if err != nil {
			continue
		}
		if (remote != nil || s.CWD == cwd || s.CWD == "") && s.CheckWorkspace(remote) == nil {
			return s, nil
		}
	}
	return nil, fmt.Errorf("no saved session for %s", cwd)
}

// LoadLatest returns the newest saved session regardless of CWD.
func LoadLatest() (*Session, error) {
	entries, err := List()
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("no saved sessions")
	}
	return Load(entries[0].ID)
}

// JsonlCompression selects the physical encoding for JSONL session artifacts.
// Ported from DSH's session-persistence-jsonl/src/format.ts.
type JsonlCompression string

const (
	// JsonlCompressionNone writes plaintext JSONL lines.
	JsonlCompressionNone JsonlCompression = "none"
	// JsonlCompressionZstd writes the event spine as concatenated independent
	// Zstandard frames while leaving meta + message lines plaintext.
	JsonlCompressionZstd JsonlCompression = "zstd"
)

// jsonlPathFor returns the JSONL artifact path for a session with optional
// zstd compression suffix, matching DSH's sessionDirectory/logPath layout.
func jsonlPathForCompressed(id string, compress bool) string {
	var suffix string
	if compress {
		suffix = logSuffix(JsonlCompressionZstd)
	} else {
		suffix = logSuffix(JsonlCompressionNone)
	}
	return filepath.Join(sessionsDir(), idElem(id)+suffix)
}

// logSuffix returns the file suffix for one compression encoding.
// Ported from DSH's logSuffix().
func logSuffix(c JsonlCompression) string {
	if c == JsonlCompressionZstd {
		return ".jsonl.zstd"
	}
	return ".jsonl"
}

// SaveWithZstd persists a session with zstd frame compression on the event
// spine, matching DSH's session-persistence-jsonl compression layer.
func SaveWithZstd(s *Session) error {
	return saveWithCompression(s, true)
}

// parseHeaderMeta reads only the first line of a session file and returns the
// parsed session metadata, without parsing the event spine or messages.
// Ported from DSH's parseHeaderMeta — used by List to avoid loading every
// session's full history just for session listing.
func parseHeaderMeta(path string) (map[string]any, error) {
	f, err := os.Open(path) // #nosec G304 -- path built from sessionsDir() + directory entry name from os.ReadDir
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	// For zstd-compressed files, we need to check the magic bytes of subsequent
	// data; but the header is always plaintext as the first line.
	reader := bufio.NewReaderSize(f, 65536)
	line, err := reader.ReadSlice('\n')
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		return nil, err
	}
	raw := bytes.TrimRight(line, "\r\n")
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// detectCompression checks whether a session file uses zstd compression by
// examining the file extension (.jsonl.zstd) or zstd magic bytes. Returns
// JsonlCompressionNone for plaintext files.
func detectCompression(path string) JsonlCompression {
	if strings.HasSuffix(path, ".jsonl.zstd") {
		return JsonlCompressionZstd
	}
	f, err := os.Open(path) // #nosec G304 -- path built from sessionsDir()+session ID
	if err != nil {
		return JsonlCompressionNone
	}
	defer func() { _ = f.Close() }()

	reader := bufio.NewReaderSize(f, 65536)
	// Skip all plaintext JSONL lines (header + messages) until we hit binary data
	for {
		if startsZstdFrame(reader) {
			return JsonlCompressionZstd
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			return JsonlCompressionNone
		}
		// If the line is not valid JSON (doesn't start with '{'), it's binary
		trimmed := bytes.TrimSpace([]byte(line))
		if len(trimmed) == 0 {
			return JsonlCompressionNone
		}
		if trimmed[0] != '{' {
			// Not JSON, likely binary zstd data without full magic on this read
			return JsonlCompressionNone
		}
		// Line is JSON — continue to next line
	}
}

// SessionLogScanResult is the structured result of scanning a session log.
// Ported from DSH's SessionLogScan interface.
type SessionLogScanResult struct {
	Meta           map[string]any
	Messages       []Message
	Events         []eventlog.WireEvent
	CommittedBytes int64 // safe truncation offset
	Error          error
}

// SessionLogScanner is an incremental JSONL session log scanner with DSH parity:
// it validates sequence ordering, tracks committed bytes, and handles torn
// final records. Ported from DSH's session-persistence-jsonl/src/format.ts
// SessionLogScanner class.
type SessionLogScanner struct {
	reader         *bufio.Reader
	meta           map[string]any
	messages       []Message
	events         []eventlog.WireEvent
	committedBytes int64
	inputBytes     int64
	issue          error
	finished       bool
}

// NewSessionLogScanner creates a scanner that reads header + messages from
// a JSONL session file (or a reader over one).
func NewSessionLogScanner(r io.Reader, logID string) *SessionLogScanner {
	return &SessionLogScanner{
		reader: bufio.NewReaderSize(r, 16*1024*1024),
	}
}

// Header returns the parsed session metadata from the first line.
func (s *SessionLogScanner) Header() map[string]any { return s.meta }

// Messages returns the parsed messages (non-event lines).
func (s *SessionLogScanner) Messages() []Message { return s.messages }

// Error returns any corruption error encountered during scanning.
func (s *SessionLogScanner) Error() error { return s.issue }

// Scan processes the next available data from the file. It reads the header
// line, then all message lines and event lines until EOF or corruption.
// Sequence ordering is validated: event seqs must be contiguous from 0.
func (s *SessionLogScanner) Scan() error {
	if s.finished {
		return s.issue
	}
	lineNo := 0
	firstLine := true
	for {
		if startsZstdFrame(s.reader) {
			s.finished = true
			return s.issue
		}
		line, lpErr := s.reader.ReadSlice('\n')
		isPrefix := errors.Is(lpErr, bufio.ErrBufferFull)
		if isPrefix {
			// Drain oversize line
			_, _ = s.reader.ReadString('\n')
			slog.Warn("session: skipped oversize line", "line", lineNo, "max", 16*1024*1024)
			s.inputBytes += int64(len(line))
			lineNo++
			firstLine = false
			continue
		}
		s.inputBytes += int64(len(line))
		if lpErr != nil && !(errors.Is(lpErr, io.EOF) && len(line) > 0) {
			if errors.Is(lpErr, io.EOF) {
				s.finished = true
				return s.issue
			}
			s.issue = lpErr
			s.finished = true
			return s.issue
		}
		raw := bytes.TrimRight(line, "\r\n")
		if len(bytes.TrimSpace(raw)) == 0 {
			if errors.Is(lpErr, io.EOF) {
				s.finished = true
				return s.issue
			}
			continue
		}
		if firstLine {
			firstLine = false
			if err := json.Unmarshal(raw, &s.meta); err != nil {
				s.issue = fmt.Errorf("parse meta line %d: %w", lineNo, err)
				s.finished = true
				return s.issue
			}
			s.committedBytes = s.inputBytes
			if errors.Is(lpErr, io.EOF) {
				s.finished = true
				return s.issue
			}
			continue
		}
		lineNo++
		s.processEventOrMessage(raw, lineNo)
		s.committedBytes = s.inputBytes // update committed boundary
		if errors.Is(lpErr, io.EOF) {
			s.finished = true
			return s.issue
		}
	}
}

// processEventOrMessage classifies a JSONL line as event, chunk row, or message.
// Validates event sequence ordering (must be contiguous from 0).
func (s *SessionLogScanner) processEventOrMessage(raw []byte, lineNo int) {
	var kind struct {
		Type string `json:"type"`
		Seq  uint64 `json:"seq"`
	}
	_ = json.Unmarshal(raw, &kind)

	if eventlog.IsStorageRecord(kind.Type) {
		decoded, derr := eventlog.DecodeStorageRecord(raw)
		if derr != nil {
			slog.Warn("session: skipped corrupted chunk row", "line", lineNo, "err", derr)
			return
		}
		s.events = append(s.events, decoded...)
		return
	}

	if eventlog.Type(kind.Type).Known() {
		var ev eventlog.WireEvent
		if jerr := json.Unmarshal(raw, &ev); jerr != nil {
			slog.Warn("session: skipped corrupted event line", "line", lineNo, "err", jerr)
			return
		}
		// Validate sequence ordering (DSH SessionLogScanner invariant)
		expectedSeq := uint64(len(s.events))
		if ev.Seq != expectedSeq {
			s.issue = fmt.Errorf("seq gap at line %d: expected %d, got %d", lineNo, expectedSeq, ev.Seq)
			return
		}
		s.events = append(s.events, ev)
		return
	}

	var msg Message
	if jerr := json.Unmarshal(raw, &msg); jerr != nil {
		slog.Warn("session: skipped corrupted line", "line", lineNo, "err", jerr)
		return
	}
	s.messages = append(s.messages, msg)
}
