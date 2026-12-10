package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/eventlog/zstdz"
	_ "modernc.org/sqlite"
)

// SQLiteEnabled selects the durable session provider for this process. User and
// project data never set the backend implicitly.
func SQLiteEnabled() (bool, error) {
	switch backend := strings.ToLower(strings.TrimSpace(os.Getenv("REFLECT_SESSION_BACKEND"))); backend {
	case "", "jsonl", generationMode:
		return false, nil
	case "sqlite":
		return true, nil
	default:
		return false, fmt.Errorf("unsupported REFLECT_SESSION_BACKEND %q (choose jsonl, sqlite, or generations)", backend)
	}
}

// ErrWriteConflict means another writer saved the session since it was loaded.
var ErrWriteConflict = errors.New("session changed since it was loaded")

// StoredRevision identifies a committed SQLite or generation snapshot. File
// sources use the file revision observed by the caller.
func (s *Session) StoredRevision() string {
	if strings.HasPrefix(s.generationRevision, "source:") {
		return ""
	}
	if s.generationRevision != "" {
		return s.generationRevision
	}
	return s.dbRevision
}

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY, revision TEXT NOT NULL DEFAULT (lower(hex(randomblob(16)))),
	header TEXT, updated_ns INTEGER NOT NULL, preview TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '', cwd TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS session_messages (
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE ON UPDATE CASCADE,
	position INTEGER NOT NULL, message TEXT NOT NULL, PRIMARY KEY(session_id, position)
);
CREATE TABLE IF NOT EXISTS session_events (
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE ON UPDATE CASCADE,
	event_no INTEGER NOT NULL, seq INTEGER NOT NULL, type TEXT NOT NULL, time INTEGER NOT NULL,
	envelope TEXT NOT NULL, codec INTEGER NOT NULL CHECK(codec IN (0,1)), data BLOB,
	PRIMARY KEY(session_id, event_no)
);
CREATE INDEX IF NOT EXISTS events_by_type ON session_events(type,session_id,seq);
CREATE VIEW IF NOT EXISTS session_summary AS
	SELECT id AS session_id, cwd, model, updated_ns,
	json_extract(header,'$.parent_session_id') AS parent_session,
	(SELECT count(*) FROM session_events e WHERE e.session_id=s.id) AS event_count
	FROM sessions s WHERE header IS NOT NULL;
PRAGMA application_id=1380338772;
PRAGMA user_version=1;`

func openSessionDB(ctx context.Context, dir string) (*sql.DB, error) {
	storeDir := filepath.Join(dir, ".segments")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(storeDir, "reflect.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// journal_mode may return SQLITE_BUSY immediately, even with busy_timeout.
	// Retry the whole idempotent initialization across processes, bounded by the
	// caller and the same five-second lock budget as ordinary transactions.
	openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	backoff := 5 * time.Millisecond
	for {
		err = initSessionDB(openCtx, db)
		if err == nil {
			return db, nil
		}
		var coded interface{ Code() int }
		if !errors.As(err, &coded) || (coded.Code()&0xff != 5 && coded.Code()&0xff != 6) {
			_ = db.Close()
			return nil, err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-openCtx.Done():
			timer.Stop()
			_ = db.Close()
			return nil, fmt.Errorf("opening session database: %w", errors.Join(openCtx.Err(), err))
		case <-timer.C:
		}
		backoff = min(2*backoff, 100*time.Millisecond)
	}
}

func initSessionDB(ctx context.Context, db *sql.DB) error {
	var applicationID, version int
	var hasTables bool
	const detect = `SELECT application_id, user_version,
		EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table')
		FROM pragma_application_id, pragma_user_version`
	if err := db.QueryRowContext(ctx, detect).Scan(&applicationID, &version, &hasTables); err != nil {
		return err
	}
	current := applicationID == 0x52464C54 && version == 1
	if !current && (applicationID != 0 || version != 0 || hasTables) {
		return fmt.Errorf("unsupported Reflect session database application %x version %d", applicationID, version)
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
			return err
		}
		if mode != "wal" {
			return fmt.Errorf("could not enable SQLite WAL journal mode: %s", mode)
		}
	}
	if current {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, sqliteSchema); err != nil {
		return err
	}
	return tx.Commit()
}

func sqliteSave(ctx context.Context, db *sql.DB, s *Session, importing bool) error {
	if _, err := eventlog.DecodeWire(s.Events); err != nil {
		return fmt.Errorf("invalid session journal: %w", err)
	}
	meta := *s
	meta.Messages, meta.Events = nil, nil
	header, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	preview := sessionPreview(s.Messages)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	const insert = "INSERT INTO sessions(id,header,updated_ns,preview,model,cwd) VALUES(?,?,?,?,?,?) "
	var rev string
	if importing {
		err = tx.QueryRowContext(ctx, insert+"ON CONFLICT(id) DO NOTHING RETURNING revision", s.ID, string(header), s.UpdatedAt.UnixNano(), preview, s.Model, s.CWD).Scan(&rev)
		if errors.Is(err, sql.ErrNoRows) {
			// A concurrent save, import or delete was first. Load its committed state.
			return nil
		}
	} else {
		err = tx.QueryRowContext(ctx, insert+`ON CONFLICT(id) DO UPDATE SET
			header=excluded.header, updated_ns=excluded.updated_ns, preview=excluded.preview,
			model=excluded.model,cwd=excluded.cwd,revision=excluded.revision
			WHERE ?='' OR sessions.revision=? RETURNING revision`,
			s.ID, string(header), s.UpdatedAt.UnixNano(), preview, s.Model, s.CWD, s.dbRevision, s.dbRevision).Scan(&rev)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWriteConflict
		}
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM session_messages WHERE session_id=?", s.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM session_events WHERE session_id=?", s.ID); err != nil {
		return err
	}
	messages, err := tx.PrepareContext(ctx, "INSERT INTO session_messages(session_id,position,message) VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer func() { _ = messages.Close() }()
	for i, msg := range s.Messages {
		data, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		if _, err := messages.ExecContext(ctx, s.ID, i, string(data)); err != nil {
			return err
		}
	}
	events, err := tx.PrepareContext(ctx, "INSERT INTO session_events(session_id,event_no,seq,type,time,envelope,codec,data) VALUES(?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer func() { _ = events.Close() }()
	for i, ev := range s.Events {
		data := ev.Data
		ev.Data = nil
		envelope, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		codec := 0
		var stored any
		if data != nil {
			stored = string(data)
		}
		if len(data) >= 1024 {
			frame, err := zstdz.CompressFrame(data)
			if err != nil {
				return err
			}
			if len(frame) < len(data) {
				codec, stored = 1, frame
			}
		}
		if _, err := events.ExecContext(ctx, s.ID, i, ev.Seq, string(ev.Type), ev.At.UnixMilli(), string(envelope), codec, stored); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.dbRevision = rev
	return nil
}

// loadSQLiteSnapshot reads messages, journal rows and revision from one snapshot.
// A nil result with no error denotes an ID that has never entered this store.
func loadSQLiteSnapshot(ctx context.Context, db *sql.DB, id string, validate bool) (*Session, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var header sql.NullString
	var sess Session
	err = tx.QueryRowContext(ctx, "SELECT header,revision FROM sessions WHERE id=?", id).Scan(&header, &sess.dbRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !header.Valid {
		return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	if err := json.Unmarshal([]byte(header.String), &sess); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT message FROM session_messages WHERE session_id=? ORDER BY position", id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var msg Message
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		sess.Messages = append(sess.Messages, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	events, err := tx.QueryContext(ctx, "SELECT envelope,codec,data FROM session_events WHERE session_id=? ORDER BY event_no", id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = events.Close() }()
	for events.Next() {
		var envelope, data []byte
		var codec int
		if err := events.Scan(&envelope, &codec, &data); err != nil {
			return nil, err
		}
		var ev eventlog.WireEvent
		if err := json.Unmarshal(envelope, &ev); err != nil {
			return nil, err
		}
		switch codec {
		case 0:
		case 1:
			data, err = zstdz.DecompressFrame(data)
			if err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported journal codec %d", codec)
		}
		ev.Data = data
		sess.Events = append(sess.Events, ev)
	}
	if err := events.Err(); err != nil {
		return nil, err
	}
	if validate {
		if _, err := eventlog.DecodeWire(sess.Events); err != nil {
			return nil, err
		}
	}
	return &sess, tx.Commit()
}

func loadSQLite(ctx context.Context, dir, id string) (*Session, error) {
	db, err := openSessionDB(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	if sess, err := loadSQLiteSnapshot(ctx, db, id, true); sess != nil || err != nil {
		return sess, err
	}
	source, err := readMigrationSource(dir, id)
	if err != nil {
		return nil, err
	}
	file := source.session
	if file == nil {
		return nil, fmt.Errorf("session %s: %w", id, ErrNotFound)
	}
	file.ID = id
	if file.UpdatedAt.IsZero() {
		file.UpdatedAt = file.CreatedAt
		if file.UpdatedAt.IsZero() {
			file.UpdatedAt = time.Now()
		}
	}
	if err := sqliteSave(ctx, db, file, true); err != nil {
		return nil, err
	}
	return loadSQLiteSnapshot(ctx, db, id, true)
}

// StoredInventory returns durable row revisions, metadata and deletion markers
// without importing file histories. JSONL-only operation returns an empty map.
func StoredInventory(ctx context.Context, dir string) (map[string]Entry, error) {
	if UsesGenerationStorage() {
		return generationEntries(ctx, dir)
	}
	return SQLiteInventory(ctx, dir)
}

// SQLiteInventory lists SQLite revisions without importing file histories.
func SQLiteInventory(ctx context.Context, dir string) (map[string]Entry, error) {
	enabled, err := SQLiteEnabled()
	if !enabled || err != nil {
		return nil, err
	}
	db, err := openSessionDB(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return sqliteEntries(ctx, db)
}

func sqliteEntries(ctx context.Context, db *sql.DB) (map[string]Entry, error) {
	rows, err := db.QueryContext(ctx, "SELECT id,revision,updated_ns,preview,model,cwd,coalesce(json_extract(header,'$.name'),''),coalesce(json_extract(header,'$.parent_session_id'),''),coalesce(json_extract(header,'$.space'),''),header IS NULL FROM sessions")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	entries := make(map[string]Entry)
	for rows.Next() {
		var e Entry
		var ns int64
		if err := rows.Scan(&e.ID, &e.Revision, &ns, &e.Preview, &e.Model, &e.CWD, &e.Name, &e.ParentSessionID, &e.Space, &e.Deleted); err != nil {
			return nil, err
		}
		e.UpdatedAt = time.Unix(0, ns)
		entries[e.ID] = e
	}
	return entries, rows.Err()
}
