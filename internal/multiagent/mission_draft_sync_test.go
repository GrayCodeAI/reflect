package mission

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Model loss of all unflushed writes. Start with an independent clone of the
// committed baseline. Only copy file contents whose sync completed and whose
// directory entries were subsequently synced. Do not read the original object
// database during replay. This models ordering, not physical device behavior.
func TestMissionDraftLostWrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires directory fsync")
	}
	for _, stop := range []string{"pending", "object", "objects-dir", "ref", "ref-dir", "report", "complete"} {
		t.Run(stop, func(t *testing.T) {
			m, wt, git := draftFixture(t)
			ctx, repo := t.Context(), m.Config.RepoDir
			restart := filepath.Join(t.TempDir(), "repo")
			git("clone", "--no-local", repo, restart)
			write := func(path string, data []byte) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			read := func(path string) []byte {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			write(filepath.Join(wt, "file"), []byte("staged\n"))
			git("-C", wt, "add", "file")
			write(filepath.Join(wt, "file"), []byte("final\n"))
			preview, err := m.RecoverDraft(ctx, repo, "feat-1", 1, false, "")
			if err != nil {
				t.Fatal(err)
			}
			branch := "reflect-recovery/" + m.ID + "/" + preview.Key[:16]
			root := filepath.Join(repo, ".git")
			objects := filepath.Join(root, "objects")
			ref := filepath.Join(root, "refs", "heads", branch)
			drafts := m.draftDir()
			contents := map[string][]byte{}
			dirs := map[string]bool{}
			var recordName string
			var record []byte
			cut := errors.New("simulated failed flush")
			flush := func(path string) error {
				var point string
				switch {
				case path == drafts && recordName == "":
					point = "pending"
				case path == drafts:
					point = "report"
				case path == objects:
					point = "objects-dir"
				case filepath.Dir(filepath.Dir(path)) == objects:
					point = "object"
				case path == ref:
					point = "ref"
				case path == filepath.Dir(ref):
					point = "ref-dir"
				}
				if point == stop {
					return cut
				}
				if err := syncDraftPath(path); err != nil {
					return err
				}
				info, err := os.Stat(path)
				if err != nil {
					return err
				}
				if info.IsDir() {
					dirs[path] = true
				} else {
					contents[path] = read(path)
				}
				if path == drafts {
					files, err := os.ReadDir(drafts)
					if err != nil {
						return err
					}
					for _, file := range files {
						if ext := filepath.Ext(file.Name()); ext == ".pending" || ext == ".json" {
							recordName = file.Name()
							record = read(filepath.Join(drafts, recordName))
						}
					}
				}
				return nil
			}
			_, err = m.recoverDraft(ctx, repo, "feat-1", 1, false, preview.Key, flush)
			if stop == "complete" && err != nil || stop != "complete" && !errors.Is(err, cut) {
				t.Fatalf("wrong save outcome: %v", err)
			}
			if stop == "pending" || stop == "object" || stop == "objects-dir" {
				if git("branch", "--list", branch) != "" {
					t.Fatal("published before storage was ready")
				}
			}
			// Replay just the durable records in separate Git and state directories.
			for path, data := range contents {
				top := objects
				if path == ref {
					top = root
				}
				persisted := true
				for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
					if !dirs[parent] {
						persisted = false
						break
					}
					if parent == top {
						break
					}
					if parent == filepath.Dir(parent) {
						t.Fatalf("unexpected sync %s", path)
					}
				}
				if persisted {
					rel, err := filepath.Rel(root, path)
					if err != nil || !filepath.IsLocal(rel) {
						t.Fatal("invalid replay path")
					}
					write(filepath.Join(restart, ".git", rel), data)
				}
			}
			if recordName != "" && (!dirs[storage.StateDir()] || !dirs[filepath.Dir(drafts)] || !dirs[filepath.Dir(filepath.Dir(drafts))]) {
				t.Fatal("missing journal parent flush")
			}
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			m.Config.RepoDir = restart
			archive := filepath.Dir(m.draftDir())
			snapshot, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(archive, "mission.json"), snapshot)
			if recordName != "" {
				write(filepath.Join(m.draftDir(), recordName), record)
			}
			loaded, err := LoadMission(archive)
			if err != nil {
				t.Fatal(err)
			}
			git("-C", restart, "fsck", "--full", "--no-reflogs")
			visible := git("-C", restart, "branch", "--list", branch) != ""
			if stop == "pending" {
				if recordName != "" || visible {
					t.Fatal("unexpected published save")
				}
				return
			}
			var d Draft
			if err := json.Unmarshal(record, &d); err != nil {
				t.Fatal(err)
			}
			if stop != "complete" {
				if !strings.HasSuffix(recordName, ".pending") {
					t.Fatal("confirmed too soon")
				}
				if _, err := loaded.RecoveryTarget(restart, d.Commit); err == nil {
					t.Fatal("accepted incomplete record")
				}
				_, err := loaded.FinishDraft(ctx, restart, d.Commit)
				if stop != "report" {
					if visible || err == nil {
						t.Fatalf("accepted unflushed branch, visible=%v err=%v", visible, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := loaded.RecoveryTarget(restart, d.Commit)
			if err != nil || !visible || git("-C", restart, "rev-parse", branch) != got.Commit || git("-C", restart, "show", got.Commit+":file") != "final" || git("-C", restart, "show", got.Staged+":file") != "staged" {
				t.Fatalf("incomplete recovery after restart, visible=%v err=%v", visible, err)
			}
		})
	}
}
