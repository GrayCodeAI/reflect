package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// openTempAuditLog points the state dir at a temp dir and opens today's
// audit log there, with recording explicitly enabled regardless of the
// ambient environment.
func openTempAuditLog(t *testing.T) (*AuditLog, string) {
	t.Helper()
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	t.Setenv("REFLECT_AUDIT_LOG", "")
	al, err := OpenAuditLog()
	if err != nil {
		t.Fatalf("OpenAuditLog: %v", err)
	}
	if al == nil {
		t.Fatal("OpenAuditLog returned nil log with recording enabled")
	}
	t.Cleanup(func() { al.Close() })
	return al, stateDir
}

func auditCtx(dir string, al *AuditLog, toolName string) context.Context {
	return WithToolContext(context.Background(), &ToolContext{
		WorkingDir:         dir,
		AllowedDirectories: []string{dir},
		AuditLog:           al,
		AuditToolName:      toolName,
	})
}

func TestOpenAuditLogCreates0600AndRoundTrips(t *testing.T) {
	al, _ := openTempAuditLog(t)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(al.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("audit file perm = %o, want 600", got)
		}
	}

	al.Record(AuditEntry{Tool: "Write", Action: "create", Path: "/tmp/x.go", BytesWritten: 42})

	entries, err := TodayEntries()
	if err != nil {
		t.Fatalf("TodayEntries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1 (%+v)", len(entries), entries)
	}
	e := entries[0]
	if e.Tool != "Write" || e.Action != "create" || e.Path != "/tmp/x.go" || e.BytesWritten != 42 {
		t.Fatalf("entry = %+v", e)
	}
	if summary := FormatAuditSummary(); !strings.Contains(summary, "/tmp/x.go") || !strings.Contains(summary, "Write create") {
		t.Fatalf("/audit summary missing entry:\n%s", summary)
	}
}

func TestOpenAuditLogEnvDisable(t *testing.T) {
	for _, v := range []string{"0", "false", "no", "off", "OFF", " Off "} {
		t.Run(v, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			t.Setenv("REFLECT_AUDIT_LOG", v)
			al, err := OpenAuditLog()
			if err != nil || al != nil {
				t.Fatalf("REFLECT_AUDIT_LOG=%q: log=%v err=%v, want (nil, nil)", v, al, err)
			}
		})
	}
}

func TestOpenAuditLogUnwritableStateDir(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_STATE_DIR", blocker)
	t.Setenv("REFLECT_AUDIT_LOG", "")
	al, err := OpenAuditLog()
	if err == nil || al != nil {
		t.Fatalf("unwritable state dir: log=%v err=%v, want error", al, err)
	}
}

func TestAuditLogRecordRotatesOnNewDay(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	t.Setenv("REFLECT_AUDIT_LOG", "")

	auditDir := filepath.Join(stateDir, "audit")
	if err := os.MkdirAll(auditDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(auditDir, "2000-01-01.jsonl")
	f, err := os.OpenFile(oldPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	al := &AuditLog{f: f, path: oldPath, day: "2000-01-01"}
	defer al.Close()

	al.Record(AuditEntry{Tool: "Write", Action: "write", Path: "/tmp/y.go", BytesWritten: 1})

	today := time.Now().Format("2006-01-02")
	data, err := os.ReadFile(filepath.Join(auditDir, today+".jsonl"))
	if err != nil {
		t.Fatalf("rotated file missing: %v", err)
	}
	if !strings.Contains(string(data), "/tmp/y.go") {
		t.Fatalf("rotated file content = %q, want entry for /tmp/y.go", data)
	}
	// The rotate-then-write path is single-write too: exactly one parseable line.
	rotated := splitByNewline(data)
	if len(rotated) != 1 {
		t.Fatalf("rotated file lines = %d, want 1 (%q)", len(rotated), data)
	}
	var rotatedEntry AuditEntry
	if err := json.Unmarshal(rotated[0], &rotatedEntry); err != nil {
		t.Fatalf("rotated line does not parse: %v (%q)", err, rotated[0])
	}
	if rotatedEntry.Path != "/tmp/y.go" {
		t.Fatalf("rotated entry = %+v, want Path=/tmp/y.go", rotatedEntry)
	}
	oldData, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(oldData) != 0 {
		t.Fatalf("old-day file got the rotated record: %q", oldData)
	}
	if al.day != today {
		t.Fatalf("day after rotate = %q, want %q", al.day, today)
	}
}

// Two AuditLog handles (independent fds and mutexes, as in production where
// each ToolService opens its own) appending concurrently to the same daily
// file must not interleave: every record is one O_APPEND Write, so every
// line in the file parses and the total count is exact.
func TestAuditLogRecordConcurrentHandles(t *testing.T) {
	al, _ := openTempAuditLog(t)

	f2, err := os.OpenFile(al.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	al2 := &AuditLog{f: f2, path: al.path, day: al.day}
	defer al2.Close()

	const perHandle = 500
	start := make(chan struct{})
	var wg sync.WaitGroup
	for hi, h := range []*AuditLog{al, al2} {
		wg.Add(1)
		go func(hi int, h *AuditLog) {
			defer wg.Done()
			<-start
			for i := 0; i < perHandle; i++ {
				h.Record(AuditEntry{
					Tool:         "Write",
					Action:       "write",
					Path:         fmt.Sprintf("/tmp/handle-%d-%d.go", hi, i),
					BytesWritten: i,
				})
			}
		}(hi, h)
	}
	close(start)
	wg.Wait()
	al.Close()
	al2.Close()

	data, err := os.ReadFile(al.path)
	if err != nil {
		t.Fatal(err)
	}
	lines := splitByNewline(data)
	if len(lines) != 2*perHandle {
		t.Fatalf("lines = %d, want exactly %d (interleaved records merge lines)", len(lines), 2*perHandle)
	}
	for i, line := range lines {
		var e AuditEntry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatalf("line %d does not parse: %v (%q)", i, err, line)
		}
		if e.Tool != "Write" || e.Action != "write" {
			t.Fatalf("line %d entry = %+v, want Write/write", i, e)
		}
	}
}

func TestWriteGuardedFileRecordsCreateAndWrite(t *testing.T) {
	al, _ := openTempAuditLog(t)
	dir := t.TempDir()
	ctx := auditCtx(dir, al, "Edit")
	path := filepath.Join(dir, "a.go")

	if err := writeGuardedFile(ctx, path, []byte("one\n"), 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := writeGuardedFile(ctx, path, []byte("two-two\n"), 0o600); err != nil {
		t.Fatalf("second write: %v", err)
	}

	entries, err := TodayEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2 (%+v)", len(entries), entries)
	}
	if entries[0].Action != "create" || entries[0].BytesWritten != 4 {
		t.Fatalf("first entry = %+v, want create/4", entries[0])
	}
	if entries[1].Action != "write" || entries[1].BytesWritten != 8 {
		t.Fatalf("second entry = %+v, want write/8", entries[1])
	}
	for _, e := range entries {
		if e.Tool != "Edit" || e.Path != path {
			t.Fatalf("entry = %+v, want Tool=Edit Path=%s", e, path)
		}
	}
}

func TestWriteGuardedFileDeniedRecordsNothing(t *testing.T) {
	al, _ := openTempAuditLog(t)
	dir := t.TempDir()
	outside := t.TempDir()
	// Allowed root is `outside`, but the target lives in `dir` — denied.
	ctx := WithToolContext(context.Background(), &ToolContext{
		WorkingDir:         outside,
		AllowedDirectories: []string{outside},
		AuditLog:           al,
		AuditToolName:      "Write",
	})
	path := filepath.Join(dir, "a.go")
	if err := writeGuardedFile(ctx, path, []byte("nope"), 0o600); err == nil {
		t.Fatal("guarded write outside allowed dirs must fail")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("denied write must not create file (stat err=%v)", err)
	}
	entries, err := TodayEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("denied write recorded %d entries, want 0 (%+v) — schema has no outcome field; denials belong to the securitylog", len(entries), entries)
	}
}

func TestWriteGuardedFileUnwiredContextSilent(t *testing.T) {
	openTempAuditLog(t) // state dir exists, but the ctx below carries no AuditLog
	dir := t.TempDir()
	ctx := WithToolContext(context.Background(), &ToolContext{
		WorkingDir:         dir,
		AllowedDirectories: []string{dir},
	})
	path := filepath.Join(dir, "a.go")
	if err := writeGuardedFile(ctx, path, []byte("ok"), 0o600); err != nil {
		t.Fatalf("unwired write: %v", err)
	}
	entries, err := TodayEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unwired context recorded %d entries, want 0", len(entries))
	}
}

func TestWriteGuardedFileClosedAuditTolerated(t *testing.T) {
	al, _ := openTempAuditLog(t)
	al.Close() // Record after Close must be a tolerated no-op

	dir := t.TempDir()
	ctx := auditCtx(dir, al, "Write")
	path := filepath.Join(dir, "a.go")
	if err := writeGuardedFile(ctx, path, []byte("data"), 0o600); err != nil {
		t.Fatalf("write with closed audit log: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "data" {
		t.Fatalf("written content = %q err=%v", data, err)
	}
}

func TestFileWriteToolRecordsAudit(t *testing.T) {
	al, _ := openTempAuditLog(t)
	dir := t.TempDir()
	ctx := auditCtx(dir, al, "Write")
	path := filepath.Join(dir, "w.go")

	write := func(content string) {
		t.Helper()
		input, _ := json.Marshal(map[string]string{"path": path, "content": content})
		if _, err := (FileWriteTool{}).Execute(ctx, input); err != nil {
			t.Fatalf("Write execute: %v", err)
		}
	}
	write("first\n")
	write("second-content\n")

	entries, err := TodayEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2 (%+v)", len(entries), entries)
	}
	if entries[0].Action != "create" || entries[0].Tool != "Write" || entries[0].BytesWritten != 6 {
		t.Fatalf("create entry = %+v", entries[0])
	}
	if entries[1].Action != "write" || entries[1].BytesWritten != len("second-content\n") {
		t.Fatalf("overwrite entry = %+v", entries[1])
	}
}

func TestApplyPatchDeleteRecordsAudit(t *testing.T) {
	al, _ := openTempAuditLog(t)
	dir := t.TempDir()
	ctx := auditCtx(dir, al, "Patch")
	path := filepath.Join(dir, "gone.go")
	if err := os.WriteFile(path, []byte("bye"), 0o600); err != nil {
		t.Fatal(err)
	}
	patch := PatchParser{patches: []FilePatch{{Path: path, IsDelete: true}}}
	if _, err := patch.ApplyAll(ctx); err != nil {
		t.Fatalf("patch delete: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file should be deleted (stat err=%v)", err)
	}
	entries, err := TodayEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Action != "delete" || entries[0].Path != path {
		t.Fatalf("entries = %+v, want one delete entry for %s", entries, path)
	}
}
