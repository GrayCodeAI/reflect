package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RenameTitle sets a session's display title (Session.Name) without
// changing its ID — the resume-picker rename (G10). Unlike RenameInDir
// (an ID move, refused on the generations backend), a title rename is a
// normal save on every backend: JSONL rewrites meta, generations appends
// a new generation, SQLite updates the snapshot. The picker already
// matches on Name (features/session.FilterEntries), so a renamed title
// is searchable immediately.
func RenameTitle(id, title string) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("session title is required")
	}
	s, err := Load(id)
	if err != nil {
		return err
	}
	s.Name = title
	return Save(s)
}

// RenameInDir moves a session to a new ID in the selected persistence backend.
func RenameInDir(dir, oldID, newID string) error {
	if err := ValidateID(oldID); err != nil {
		return err
	}
	if err := ValidateID(newID); err != nil {
		return fmt.Errorf("invalid session name: %w", err)
	}
	if UsesGenerationStorage() {
		return errors.New("immutable generation histories keep their session ID; use a session fork to create another ID")
	}
	sqlite, err := SQLiteEnabled()
	if err != nil {
		return err
	}
	if !sqlite {
		if oldID != newID {
			for _, ext := range []string{".json", ".jsonl", ".jsonl.zstd", ".wal"} {
				if _, err := os.Lstat(filepath.Join(dir, newID+ext)); err == nil {
					return fmt.Errorf("session %s already exists", newID)
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
		// Rename every representation so a shadowed file cannot reintroduce
		// the old ID. Keep the historical filesystem rename behavior.
		var moved []string
		for _, ext := range []string{".json", ".jsonl", ".jsonl.zstd"} {
			from, to := filepath.Join(dir, oldID+ext), filepath.Join(dir, newID+ext)
			if _, err := os.Lstat(from); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			if err := os.Rename(from, to); err != nil {
				for _, prior := range moved {
					_ = os.Rename(filepath.Join(dir, newID+prior), filepath.Join(dir, oldID+prior))
				}
				return err
			}
			moved = append(moved, ext)
		}
		if len(moved) == 0 {
			return ErrNotFound
		}
		return nil
	}
	ctx := context.Background()
	old, err := loadSQLite(ctx, dir, oldID)
	if err != nil || oldID == newID {
		return err
	}
	// A still-unimported JSON/JSONL destination is also in use.
	if _, err := loadSQLite(ctx, dir, newID); err == nil {
		return fmt.Errorf("session %s already exists", newID)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	db, err := openSessionDB(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE id=? AND header IS NULL", newID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE sessions SET id=?,header=json_set(header,'$.id',?),revision=lower(hex(randomblob(16)))
		WHERE id=? AND revision=?`, newID, newID, oldID, old.dbRevision)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return err
		}
		return ErrWriteConflict
	}
	// The imported source is retained, but cannot be reimported under the old name.
	if _, err := tx.ExecContext(ctx, "INSERT INTO sessions(id,updated_ns) VALUES(?,?)", oldID, time.Now().UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}
