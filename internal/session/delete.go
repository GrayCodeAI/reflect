package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Delete removes a logical session and all of its file encodings. SQLite keeps
// an empty revision marker to prevent an in-flight import from recreating it.
func Delete(id string) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	dir := sessionsDir()
	_ = os.Remove(filepath.Join(dir, idElem(id)+PendingApprovalsSuffix))
	if UsesGenerationStorage() {
		ctx := context.Background()
		base, err := loadGenerationState(ctx, dir, id)
		if err != nil {
			return err
		}
		if base.session == nil {
			return ErrNotFound
		}
		err = writeGeneration(ctx, dir, id, nil, false, base)
		return err
	}
	var paths []string
	for _, suffix := range []string{".jsonl.zstd", ".jsonl", ".json"} {
		path := filepath.Join(dir, idElem(id)+suffix)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			return fmt.Errorf("session artifact is a directory: %s", path)
		}
		paths = append(paths, path)
	}
	sqlite, err := SQLiteEnabled()
	if err != nil {
		return err
	}
	removed := len(paths) != 0
	if sqlite {
		ctx := context.Background()
		db, err := openSessionDB(ctx, dir)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		result, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO sessions(id, updated_ns)
			SELECT ?,? WHERE ? OR EXISTS(SELECT 1 FROM sessions WHERE id=? AND header IS NOT NULL)`,
			id, time.Now().UnixNano(), removed, id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		removed = removed || n > 0
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if !removed {
		return fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	return nil
}
