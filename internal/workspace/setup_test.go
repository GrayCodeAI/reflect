package workspace

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unicode/utf8"
)

func TestWorktreeSetupHookCreatesMarker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("setup hook is a bash script")
	}
	source := t.TempDir()
	wt := t.TempDir()
	// Script lives only in the source repo (uncommitted .reflect/), the
	// fan-out/mission discovery fallback. It must run with cwd=worktree.
	writeFile(t, filepath.Join(source, ".reflect", "worktree.setup.sh"),
		"#!/bin/sh\nprintf '%s' \"$REFLECT_WORKTREE\" > setup-marker.txt\necho installed\n")

	res, err := RunWorktreeSetupHook(context.Background(), source, wt, SetupOptions{})
	if err != nil {
		t.Fatalf("hook err: %v", err)
	}
	if res.Outcome != SetupRan {
		t.Fatalf("outcome = %s detail=%s output=%s", res.Outcome, res.Detail, res.Output)
	}
	marker, err := os.ReadFile(filepath.Join(wt, "setup-marker.txt"))
	if err != nil {
		t.Fatalf("marker not created in worktree: %v (hook ran in wrong dir?)", err)
	}
	if canon, _ := guardedAbs(wt); string(marker) != canon {
		t.Fatalf("REFLECT_WORKTREE = %q, want %q", marker, canon)
	}
}

func TestWorktreeSetupHookCheckedInWinsAndFailureContinues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("setup hook is a bash script")
	}
	source := t.TempDir()
	wt := t.TempDir()
	writeFile(t, filepath.Join(source, ".reflect", "worktree.setup.sh"), "echo source-script\n")
	writeFile(t, filepath.Join(wt, ".reflect", "worktree.setup.sh"),
		"#!/bin/sh\necho checked-in\nexit 3\n")

	res, err := RunWorktreeSetupHook(context.Background(), source, wt, SetupOptions{})
	if err != nil {
		t.Fatalf("hook failure must be data (warn+continue), err: %v", err)
	}
	if res.Outcome != SetupFailed || res.ExitCode != 3 {
		t.Fatalf("outcome=%s exit=%d detail=%s", res.Outcome, res.ExitCode, res.Detail)
	}
	if res.Script == "" || filepath.Dir(filepath.Dir(res.Script)) != mustCanon(t, wt) {
		t.Fatalf("checked-in worktree script should win, script=%s", res.Script)
	}
}

func TestWorktreeSetupHookAbsentAndSymlinkBlocked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on windows")
	}
	source := t.TempDir()
	wt := t.TempDir()
	res, err := RunWorktreeSetupHook(context.Background(), source, wt, SetupOptions{})
	if err != nil || res.Outcome != SetupAbsent {
		t.Fatalf("absent: res=%+v err=%v", res, err)
	}

	// .reflect symlinked out of the worktree -> blocked, never executed.
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "worktree.setup.sh"), "echo pwned > pwned.txt\n")
	if err := os.Symlink(filepath.Join(wt, ".reflect"), filepath.Join(wt, ".reflect-link")); err == nil {
		_ = os.Remove(filepath.Join(wt, ".reflect-link"))
	}
	if err := os.Symlink(outside, filepath.Join(wt, ".reflect")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	res, err = RunWorktreeSetupHook(context.Background(), source, wt, SetupOptions{})
	if err != nil {
		t.Fatalf("blocked err: %v", err)
	}
	if res.Outcome != SetupBlocked {
		t.Fatalf("outcome=%s detail=%s", res.Outcome, res.Detail)
	}
	if _, err := os.Stat(filepath.Join(wt, "pwned.txt")); !os.IsNotExist(err) {
		t.Fatal("blocked hook must never execute")
	}
}

// The 8192-byte tail cut of stored hook output must not tear a
// multi-byte rune straddling the window start.
func TestWorktreeSetupHookTailCutStaysValidUTF8(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("setup hook is a bash script")
	}
	source := t.TempDir()
	wt := t.TempDir()
	// 10 a-bytes, a 4-byte astral rune, then 8189 b-bytes (8203 total):
	// the tail window starts at byte 11, inside the rune.
	writeFile(t, filepath.Join(wt, ".reflect", "worktree.setup.sh"),
		"#!/bin/sh\nhead -c 10 /dev/zero | tr '\\0' 'a'\nprintf '\U0001F680'\nhead -c 8189 /dev/zero | tr '\\0' 'b'\n")

	res, err := RunWorktreeSetupHook(context.Background(), source, wt, SetupOptions{})
	if err != nil {
		t.Fatalf("hook err: %v", err)
	}
	if res.Outcome != SetupRan {
		t.Fatalf("outcome = %s detail=%s", res.Outcome, res.Detail)
	}
	if !utf8.ValidString(res.Output) {
		t.Fatalf("stored output is not valid UTF-8 (len=%d)", len(res.Output))
	}
	if len(res.Output) > 8192 {
		t.Fatalf("stored output exceeds the tail cap: %d bytes", len(res.Output))
	}
}

func mustCanon(t *testing.T, p string) string {
	t.Helper()
	c, err := guardedAbs(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
