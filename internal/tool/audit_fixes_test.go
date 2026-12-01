package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"net/http"
	"net/http/httptest"
)

func TestReflectFix_BackupSameSecond(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	path := filepath.Join(tmp, "f.txt")
	os.WriteFile(path, []byte("a"), 0o644)
	bp1, err := BackupFile(path)
	if err != nil || bp1 == "" {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte("b"), 0o644)
	bp2, err := BackupFile(path)
	if err != nil || bp2 == "" {
		t.Fatal(err)
	}
	if bp1 == bp2 {
		t.Fatalf("same backup path: %s", bp1)
	}
	if len(ListBackups(path)) < 2 {
		t.Fatal("expected >=2 backups")
	}
}

func TestReflectFix_PatchSensitive(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, ".env")
	os.WriteFile(p, []byte("x"), 0o644)
	if err := Apply(&FilePatch{Path: p, Hunks: []Hunk{{OldLines: []string{"x"}, NewLines: []string{"y"}}}}); err == nil {
		t.Fatal("expected error")
	}
}

func TestReflectFix_AutoImportBlankLine(t *testing.T) {
	ai := NewAutoImporter()
	code := "package main\n\nimport (\n\t\"os\"\n)\n\nfunc main() {\n\tos.Exit(1)\n\tfmt.Println(\"hi\")\n\tchi.NewRouter()\n}\n"
	fixes := []ImportFix{{Package: "fmt", Path: "fmt"}, {Package: "chi", Path: "github.com/go-chi/chi/v5"}}
	res := ai.ApplyFixes(code, fixes)
	if !strings.Contains(res, "\t\"os\"\n\t\"fmt\"\n\n\t\"github.com/go-chi/chi/v5\"") {
		t.Fatalf("unexpected grouping:\n%s", res)
	}
}

func TestReflectFix_BrowserCtx(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := BrowserTool{}.Execute(ctx, json.RawMessage(`{"action":"navigate","url":"https://example.com"}`))
	if err == nil {
		t.Fatal("expected ctx error")
	}
}

func TestReflectFix_BatchProcessingStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"b1","processing_status":"ended"}`))
	}))
	defer srv.Close()
	old := batchBaseURL
	batchBaseURL = srv.URL
	defer func() { batchBaseURL = old }()
	st, _, err := batchStatus(context.Background(), "k", "b1")
	if err != nil || st != "ended" {
		t.Fatalf("status=%s err=%v", st, err)
	}
}

func TestReflectFix_UndoCrossProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	projA := t.TempDir()
	projB := t.TempDir()
	fileA := filepath.Join(projA, "a.txt")
	fileB := filepath.Join(projB, "b.txt")
	os.WriteFile(fileA, []byte("origA"), 0o644)
	os.WriteFile(fileB, []byte("origB"), 0o644)
	os.Chdir(projA)
	BackupFile(fileA)
	os.WriteFile(fileA, []byte("modA"), 0o644)
	os.Chdir(projB)
	BackupFile(fileB)
	os.WriteFile(fileB, []byte("modB"), 0o644)
	restored, err := UndoLatest()
	if err != nil {
		t.Fatal(err)
	}
	if restored != fileB {
		t.Fatalf("restored %s, want %s", restored, fileB)
	}
	dataA, _ := os.ReadFile(fileA)
	if string(dataA) != "modA" {
		t.Fatalf("project A changed: %s", dataA)
	}
}
