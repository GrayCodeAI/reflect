package sessionquery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Indexer manages incremental full-text indexing of sessions.
type Indexer struct {
	db          *DB
	sessionsDir string
	mu          sync.Mutex
}

// NewIndexer creates a new session indexer.
func NewIndexer(db *DB, sessionsDir string) *Indexer {
	if sessionsDir == "" {
		sessionsDir = storage.SessionsDir()
	}
	return &Indexer{
		db:          db,
		sessionsDir: sessionsDir,
	}
}

// IndexSession indexes or updates a single session if modified.
func (idx *Indexer) IndexSession(ctx context.Context, sessionID string) (bool, error) {
	stored, err := session.StoredInventory(ctx, idx.sessionsDir)
	if err != nil {
		return false, err
	}
	return idx.indexSession(ctx, sessionID, stored[sessionID])
}

func (idx *Indexer) indexSession(ctx context.Context, sessionID string, entry session.Entry) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}

	conn := idx.db.Conn()
	if conn == nil {
		return false, fmt.Errorf("database connection closed")
	}

	modTimeNano, signature, err := idx.signature(sessionID, entry)
	if err != nil {
		if errors.Is(err, session.ErrNotFound) {
			if removeErr := idx.removeSessionLocked(ctx, conn, sessionID); removeErr != nil {
				return false, removeErr
			}
		}
		return false, err
	}
	var stored string
	err = conn.QueryRowContext(ctx, "SELECT file_signature FROM sessions_meta WHERE session_id = ?", sessionID).Scan(&stored)
	if err == nil && stored == signature {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := idx.writeSession(ctx, tx, sessionID, modTimeNano, signature); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failed to commit indexing transaction: %w", err)
	}

	return true, nil
}

func (idx *Indexer) signature(id string, entry session.Entry) (int64, string, error) {
	if err := session.ValidateID(id); err != nil {
		return 0, "", err
	}
	if entry.Deleted {
		return 0, "", session.ErrNotFound
	}
	if entry.Revision != "" {
		return entry.UpdatedAt.UnixNano(), entry.Revision, nil
	}
	return idx.fileSignature(id)
}

// writeSession refreshes both tables in the caller's transaction. A full
// rebuild shares one transaction across all sessions and the schema reset.
func (idx *Indexer) writeSession(ctx context.Context, tx *sql.Tx, sessionID string, modTimeNano int64, signature string) error {
	// Load session
	sess, err := session.LoadFromDirContext(ctx, idx.sessionsDir, sessionID)
	if err != nil {
		return fmt.Errorf("failed to load session %s for indexing: %w", sessionID, err)
	}
	if revision := sess.StoredRevision(); revision != "" {
		signature = revision
		modTimeNano = sess.UpdatedAt.UnixNano()
	}

	// Delete old records
	if _, err := tx.ExecContext(ctx, "DELETE FROM messages_fts WHERE session_id = ?", sessionID); err != nil {
		return fmt.Errorf("failed to clear old FTS entries for %s: %w", sessionID, err)
	}

	// Insert message records
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO messages_fts(session_id, role, msg_index, content) VALUES (?, ?, ?, ?)")
	if err != nil {
		return fmt.Errorf("failed to prepare FTS insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	msgCount := 0
	for i, msg := range sess.Messages {
		content := extractMessageContent(&msg)
		if strings.TrimSpace(content) == "" {
			continue
		}
		msgCount++
		if _, err := stmt.ExecContext(ctx, sessionID, msg.Role, i, content); err != nil {
			return fmt.Errorf("failed to insert FTS entry: %w", err)
		}
	}

	// Upsert sessions_meta
	workspace := sess.CWD
	if workspace == "" {
		workspace = "."
	}

	updatedAtUnix := sess.UpdatedAt.Unix()
	if updatedAtUnix <= 0 {
		updatedAtUnix = time.Now().Unix()
	}

	upsertMeta := `
INSERT INTO sessions_meta(session_id, workspace, model, provider, updated_at, message_count, file_mod_time, file_signature)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
    workspace = excluded.workspace,
    model = excluded.model,
    provider = excluded.provider,
    updated_at = excluded.updated_at,
    message_count = excluded.message_count,
    file_mod_time = excluded.file_mod_time,
    file_signature = excluded.file_signature;
`
	if _, err := tx.ExecContext(ctx, upsertMeta, sessionID, workspace, sess.Model, sess.Provider, updatedAtUnix, msgCount, modTimeNano, signature); err != nil {
		return fmt.Errorf("failed to upsert session meta: %w", err)
	}

	return nil
}

// fileSignature covers the primary session and any legacy JSON fallback used by
// the loader. An encoding change can preserve the original file's mtime.
func (idx *Indexer) fileSignature(id string) (int64, string, error) {
	var signature strings.Builder
	var primaryModTime int64
	for _, suffix := range []string{".jsonl.zstd", ".jsonl", ".json"} {
		if suffix == ".jsonl" && signature.Len() != 0 {
			continue // session.LoadFromDir prefers compressed JSONL when both exist.
		}
		info, err := os.Stat(filepath.Join(idx.sessionsDir, id+suffix))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, "", err
		}
		if signature.Len() == 0 {
			primaryModTime = info.ModTime().UnixNano()
		}
		fmt.Fprintf(&signature, "%s:%d:%d/", suffix, info.ModTime().UnixNano(), info.Size())
	}
	if signature.Len() == 0 {
		return 0, "", fmt.Errorf("session %s: %w", id, session.ErrNotFound)
	}
	return primaryModTime, signature.String(), nil
}

func (idx *Indexer) removeSessionLocked(ctx context.Context, conn *sql.DB, sessionID string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM messages_fts WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions_meta WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	return tx.Commit()
}

// activeSessions merges the filesystem and the storage backend. A stored
// deletion takes precedence over any files still awaiting cleanup.
func (idx *Indexer) activeSessions(ctx context.Context) (map[string]session.Entry, error) {
	entries, err := os.ReadDir(idx.sessionsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read sessions directory: %w", err)
	}
	stored, err := session.StoredInventory(ctx, idx.sessionsDir)
	if err != nil {
		return nil, err
	}
	active := make(map[string]session.Entry, len(stored))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.IsDir() {
			continue
		}
		if id, ok := session.IDFromFilename(entry.Name()); ok && !stored[id].Deleted {
			active[id] = stored[id]
		}
	}
	for id, entry := range stored {
		if !entry.Deleted {
			active[id] = entry
		}
	}
	return active, nil
}

// SyncAll incrementally indexes all session files and removes deleted ones.
func (idx *Indexer) SyncAll(ctx context.Context) (int, error) {
	active, err := idx.activeSessions(ctx)
	if err != nil {
		return 0, err
	}
	indexed := 0
	for id, entry := range active {
		updated, err := idx.indexSession(ctx, id, entry)
		if err != nil {
			return indexed, fmt.Errorf("index session %s: %w", id, err)
		}
		if updated {
			indexed++
		}
	}

	conn := idx.db.Conn()
	if conn == nil {
		return indexed, fmt.Errorf("database connection closed")
	}
	stale, err := staleSessions(ctx, conn, active)
	if err != nil {
		return indexed, fmt.Errorf("find stale sessions: %w", err)
	}
	for _, id := range stale {
		// A writer may have published a new revision since ReadDir.
		if _, err := idx.IndexSession(ctx, id); err != nil && !errors.Is(err, session.ErrNotFound) {
			return indexed, err
		}
	}
	return indexed, nil
}

// Release the single database connection before rechecking any stale IDs.
func staleSessions(ctx context.Context, conn *sql.DB, active map[string]session.Entry) ([]string, error) {
	rows, err := conn.QueryContext(ctx, "SELECT session_id FROM sessions_meta")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var stale []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if _, ok := active[id]; !ok {
			stale = append(stale, id)
		}
	}
	return stale, rows.Err()
}

// RebuildIndex replaces the whole index atomically. If a session cannot be
// read or a write fails, the last complete index remains usable.
func (idx *Indexer) RebuildIndex(ctx context.Context) error {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	conn := idx.db.Conn()
	if conn == nil {
		return fmt.Errorf("database connection closed")
	}
	active, err := idx.activeSessions(ctx)
	if err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	const dropSQL = "DROP TABLE IF EXISTS messages_fts; DROP TABLE IF EXISTS sessions_meta;"
	if _, err := tx.ExecContext(ctx, dropSQL); err != nil {
		return fmt.Errorf("drop index tables: %w", err)
	}
	if _, err := tx.ExecContext(ctx, schemaDDL); err != nil {
		return fmt.Errorf("recreate index tables: %w", err)
	}
	for id, entry := range active {
		if err := ctx.Err(); err != nil {
			return err
		}
		modTime, signature, err := idx.signature(id, entry)
		if err != nil {
			return fmt.Errorf("read session signature %s: %w", id, err)
		}
		if err := idx.writeSession(ctx, tx, id, modTime, signature); err != nil {
			return fmt.Errorf("rebuild session %s: %w", id, err)
		}
	}
	return tx.Commit()
}

func extractMessageContent(msg *session.Message) string {
	var sb strings.Builder
	if msg.Content != "" {
		sb.WriteString(msg.Content)
		sb.WriteString(" ")
	}
	for _, p := range msg.ContentParts {
		if p.Type == "text" && p.Text != "" {
			sb.WriteString(p.Text)
			sb.WriteString(" ")
		}
	}
	for _, tc := range msg.ToolUse {
		if tc.Name != "" {
			sb.WriteString(tc.Name)
			sb.WriteString(" ")
		}
	}
	for _, tr := range msg.ToolResults {
		if tr.Content != "" {
			sb.WriteString(tr.Content)
			sb.WriteString(" ")
		}
	}
	return strings.TrimSpace(sb.String())
}
