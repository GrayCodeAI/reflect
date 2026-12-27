package snapshot

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func setupTestProject(t *testing.T) string {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	run(t, dir, "git", "init")
	run(t, dir, "git", "config", "user.email", "test@test.com")
	run(t, dir, "git", "config", "user.name", "Test")
	run(t, dir, "git", "config", "commit.gpgsign", "false")
	run(t, dir, "git", "config", "tag.gpgsign", "false")
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-m", "initial")
	return dir
}

func TestTrackerSeparatesProjectHistory(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	projectA, projectB := t.TempDir(), t.TempDir()
	for _, dir := range []string{projectA, projectB} {
		if err := os.WriteFile(filepath.Join(dir, "project.txt"), []byte(dir), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first, second := New(projectA), New(projectB)
	if err := first.Init(); err != nil {
		t.Fatal(err)
	}
	hash, err := first.Track("first project")
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Init(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Track("second project"); err != nil {
		t.Fatal(err)
	}
	history, err := New(projectA).History(10)
	if err != nil || len(history) != 1 || history[0].Hash != hash {
		t.Fatalf("unexpected history for first project: %+v, %v", history, err)
	}
	if err := second.Restore(hash); err == nil {
		t.Fatal("second project accepted the first project's snapshot")
	}
	data, err := os.ReadFile(filepath.Join(projectB, "project.txt"))
	if err != nil || string(data) != projectB {
		t.Fatalf("second project changed: %q, %v", data, err)
	}
}

func TestTrackerFirstEmptySnapshot(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	tracker := New(t.TempDir())
	if err := tracker.Init(); err != nil {
		t.Fatal(err)
	}
	hash, err := tracker.Track("empty project")
	if err != nil || hash == "" {
		t.Fatalf("initial snapshot = %q, %v", hash, err)
	}
	next, err := tracker.Track("still empty")
	if err != nil || next != hash {
		t.Fatalf("unchanged snapshot = %q, %v; want %q", next, err, hash)
	}
}

func run(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), name, args...)
	cmd.Dir = dir
	cmd.Env = append(
		os.Environ(),
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=commit.gpgsign",
		"GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=tag.gpgsign",
		"GIT_CONFIG_VALUE_1=false",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v failed: %s: %v", name, args, out, err)
	}
}

func TestTracker_Init(t *testing.T) {
	dir := setupTestProject(t)
	tracker := New(dir)

	if err := tracker.Init(); err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	if err := tracker.Init(); err != nil {
		t.Fatalf("Second Init failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(tracker.shadowDir, ".git")); err != nil {
		t.Errorf("shadow git repo not initialized at %s: %v", tracker.shadowDir, err)
	}
}

func TestTracker_TrackAndHistory(t *testing.T) {
	dir := setupTestProject(t)
	tracker := New(dir)
	tracker.Init()

	hash1, err := tracker.Track("first snapshot")
	if err != nil {
		t.Fatalf("Track 1 failed: %v", err)
	}
	if hash1 == "" {
		t.Error("expected non-empty hash")
	}

	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)

	hash2, err := tracker.Track("added main func")
	if err != nil {
		t.Fatalf("Track 2 failed: %v", err)
	}
	if hash2 == hash1 {
		t.Error("second snapshot should have different hash")
	}

	history, err := tracker.History(10)
	if err != nil {
		t.Fatalf("History failed: %v", err)
	}
	if len(history) < 2 {
		t.Errorf("expected at least 2 snapshots, got %d", len(history))
	}
}

func TestTracker_Restore(t *testing.T) {
	dir := setupTestProject(t)
	tracker := New(dir)
	tracker.Init()

	hash1, _ := tracker.Track("original")

	os.WriteFile(filepath.Join(dir, "main.go"), []byte("MODIFIED\n"), 0o644)
	tracker.Track("modified")

	data, _ := os.ReadFile(filepath.Join(dir, "main.go"))
	if string(data) != "MODIFIED\n" {
		t.Fatal("file should be modified")
	}

	if err := tracker.Restore(hash1); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}

	data, _ = os.ReadFile(filepath.Join(dir, "main.go"))
	if string(data) != "package main\n" {
		t.Errorf("expected original content after restore, got: %q", string(data))
	}
}

// People go on working after the agent's last change, and nothing has recorded
// that when they restore a snapshot.
func TestTracker_RestoreLosesNothing(t *testing.T) {
	dir := setupTestProject(t)
	tracker := New(dir)
	if err := tracker.Init(); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want map[string]string) {
		t.Helper()
		for name, content := range want {
			got, err := os.ReadFile(filepath.Join(dir, name))
			if content == "" && !os.IsNotExist(err) {
				t.Errorf("%s = %q, want no such file", name, got)
			} else if string(got) != content {
				t.Errorf("%s = %q, %v, want %q", name, got, err, content)
			}
		}
	}

	before, err := tracker.Track("before the agent")
	if err != nil {
		t.Fatal(err)
	}
	write("agent.go", "package agent\n")
	if _, err := tracker.Track("Write"); err != nil {
		t.Fatal(err)
	}
	write("main.go", "package main // by hand\n")
	write("notes.txt", "by hand\n")

	if err := tracker.Restore(before); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{"main.go": "package main\n", "agent.go": "", "notes.txt": ""})

	history, err := tracker.History(1)
	if err != nil || len(history) == 0 {
		t.Fatalf("no snapshots: %v", err)
	}
	if err := tracker.Restore(history[0].Hash); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{"main.go": "package main // by hand\n", "agent.go": "package agent\n", "notes.txt": "by hand\n"})
}

// The agent takes snapshots in the background. Meanwhile /snapshot looks at the
// history, and another window works on the same project.
func TestTracker_LeavesARunningSnapshotAlone(t *testing.T) {
	dir := setupTestProject(t)
	first, second := New(dir), New(dir)
	if err := first.Init(); err != nil {
		t.Fatal(err)
	}
	// Git runs the filter in the middle of a snapshot.
	started, finish := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "finish")
	filter := fmt.Sprintf("touch '%s'; until test -e '%s'; do sleep 0.05; done; cat", started, finish)
	if err := first.gitWork("config", "filter.wait.clean", filter); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{".gitattributes": "*.txt filter=wait\n", "a.txt": "a\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := first.Track("first")
		firstDone <- err
	}()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		} else if time.Since(start) > 30*time.Second {
			t.Fatal("the first snapshot did not start")
		}
	}

	if _, err := second.History(1); err != nil {
		t.Errorf("history during a snapshot: %v", err)
	}
	go func() {
		_, err := second.Track("second")
		secondDone <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if err := os.WriteFile(finish, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-firstDone; err != nil {
		t.Errorf("first snapshot: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Errorf("second snapshot: %v", err)
	}
	if _, err := first.Track("third"); err != nil {
		t.Errorf("a later snapshot: %v", err)
	}
}

// The files as they are now count, not those of the last snapshot: Reflect takes
// its snapshot before a run changes anything.
func TestChangesSinceASnapshot(t *testing.T) {
	dir := setupTestProject(t)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{"grows.txt": "one\n", "goes away.txt": "one\ntwo\n", "picture.bin": "\x00\x01", "stays.txt": "same\n"} {
		write(name, text)
	}
	tracker := New(dir)
	if err := tracker.Init(); err != nil {
		t.Fatal(err)
	}
	hash, err := tracker.Track("before Edit")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := tracker.Changes(hash); err != nil || len(got) != 0 {
		t.Fatalf("before any change: %v, error %v", got, err)
	}

	write("grows.txt", "one\ntwo\n")
	write("größer new.txt", "one\n")
	write("picture.bin", "\x00\x02")
	if err := os.Remove(filepath.Join(dir, "goes away.txt")); err != nil {
		t.Fatal(err)
	}
	got, err := tracker.Changes(hash)
	want := []FileDiff{
		{File: "goes away.txt", Deletions: 2, Status: "deleted"},
		{File: "grows.txt", Additions: 1, Status: "modified"},
		{File: "größer new.txt", Additions: 1, Status: "added"},
		{File: "picture.bin", Status: "modified"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("changes = %+v, error %v\nwant %+v", got, err, want)
	}
	if _, err := tracker.Changes("nosuch"); err == nil || !strings.Contains(err.Error(), "nosuch") {
		t.Errorf("an unknown snapshot: %v", err)
	}
}

func TestRestoreReturnsExactBackupAndUsesOnlyShadowIndex(t *testing.T) {
	dir := setupTestProject(t)
	index := filepath.Join(t.TempDir(), "user-index")
	t.Setenv("GIT_INDEX_FILE", index)
	pt := New(dir)
	if err := pt.Init(); err != nil {
		t.Fatal(err)
	}
	start, err := pt.Track("start")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "main.go")
	if err := os.WriteFile(path, []byte("user edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pt.RestoreCtx(t.Context(), "--force"); err == nil {
		t.Fatal("accepted option")
	}
	backup, err := pt.RestoreCtx(t.Context(), start)
	if err != nil || backup == "" || backup == start {
		t.Fatalf("recovery point %q %v", backup, err)
	}
	if err := pt.Restore(backup); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "user edit" {
		t.Fatalf("loss: %q", b)
	}
	if _, err := os.Stat(index); !os.IsNotExist(err) {
		t.Fatal("snapshot touched the caller's index")
	}
}
