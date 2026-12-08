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

	if err := session.ValidateID(sessionID); err != nil {
		return false, err
	}
	modTimeNano, signature := entry.UpdatedAt.UnixNano(), entry.Revision
	var err error
	switch {
	case entry.Deleted:
		err = session.ErrNotFound
	case signature == "":
		modTimeNano, signature, err = idx.fileSignature(sessionID)
	}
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

	// Load session
	sess, err := session.LoadFromDirContext(ctx, idx.sessionsDir, sessionID)
	if err != nil {
		return false, fmt.Errorf("failed to load session %s for indexing: %w", sessionID, err)
	}
	if revision := sess.StoredRevision(); revision != "" {
		signature = revision
		modTimeNano = sess.UpdatedAt.UnixNano()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Delete old records
	if _, err := tx.ExecContext(ctx, "DELETE FROM messages_fts WHERE session_id = ?", sessionID); err != nil {
		return false, fmt.Errorf("failed to clear old FTS entries for %s: %w", sessionID, err)
	}

	// Insert message records
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO messages_fts(session_id, role, msg_index, content) VALUES (?, ?, ?, ?)")
	if err != nil {
		return false, fmt.Errorf("failed to prepare FTS insert: %w", err)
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
			return false, fmt.Errorf("failed to insert FTS entry: %w", err)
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
		return false, fmt.Errorf("failed to upsert session meta: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failed to commit indexing transaction: %w", err)
	}

	return true, nil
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

// SyncAll incrementally indexes all session files in sessionsDir and removes deleted ones.
func (idx *Indexer) SyncAll(ctx context.Context) (int, error) {
	entries, err := os.ReadDir(idx.sessionsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("failed to read sessions directory: %w", err)
	}

	activeIDs := make(map[string]bool)
	indexedCount := 0

	stored, err := session.StoredInventory(ctx, idx.sessionsDir)
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return indexedCount, err
		}
		if entry.IsDir() {
			continue
		}
		sessionID, ok := session.IDFromFilename(entry.Name())
		if !ok || stored[sessionID].Deleted {
			continue
		}
		activeIDs[sessionID] = true
	}
	for id, entry := range stored {
		if !entry.Deleted {
			activeIDs[id] = true
		}
	}
	for sessionID := range activeIDs {
		if err := ctx.Err(); err != nil {
			return indexedCount, err
		}
		updated, err := idx.indexSession(ctx, sessionID, stored[sessionID])
		if err != nil {
			continue
		}
		if updated {
			indexedCount++
		}
	}

	// Clean up stale sessions in database no longer present on disk
	conn := idx.db.Conn()
	if conn != nil {
		rows, err := conn.QueryContext(ctx, "SELECT session_id FROM sessions_meta")
		if err == nil {
			var staleIDs []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err == nil {
					if !activeIDs[id] {
						staleIDs = append(staleIDs, id)
					}
				}
			}
			_ = rows.Close()

			for _, id := range staleIDs {
				// The writer may have published an artifact since ReadDir.
				if _, err := idx.IndexSession(ctx, id); err != nil && !errors.Is(err, session.ErrNotFound) {
					return indexedCount, err
				}
			}
		}
	}

	return indexedCount, nil
}

// RebuildIndex drops all existing index tables and re-indexes all sessions from scratch.
func (idx *Indexer) RebuildIndex(ctx context.Context) error {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	conn := idx.db.Conn()
	if conn == nil {
		return fmt.Errorf("database connection closed")
	}

	dropSQL := `
DROP TABLE IF EXISTS messages_fts;
DROP TABLE IF EXISTS sessions_meta;
`
	if _, err := conn.ExecContext(ctx, dropSQL); err != nil {
		return fmt.Errorf("failed to drop tables: %w", err)
	}

	if _, err := conn.ExecContext(ctx, schemaDDL); err != nil {
		return fmt.Errorf("failed to recreate schema: %w", err)
	}

	idx.mu.Unlock()
	_, err := idx.SyncAll(ctx)
	idx.mu.Lock()
	return err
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
