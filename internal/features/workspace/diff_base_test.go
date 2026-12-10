package workspace

import (
	"strings"
	"testing"
)

func fakeGit(t *testing.T, seen *[]string) GitOutputFunc {
	t.Helper()
	return func(args ...string) (string, error) {
		key := strings.Join(args, " ")
		*seen = append(*seen, key)
		switch {
		case strings.HasSuffix(key, "--stat"):
			return "1 file changed", nil
		default:
			return "diff-body", nil
		}
	}
}

func TestDiffForBaseHeadAndStaged(t *testing.T) {
	var seen []string
	got, err := DiffForBaseWith(fakeGit(t, &seen), "head")
	if err != nil || !strings.Contains(got, "diff-body") {
		t.Fatalf("head: got=%q err=%v seen=%v", got, err, seen)
	}
	found := false
	for _, s := range seen {
		if s == "diff --no-color HEAD" {
			found = true
		}
	}
	if !found {
		t.Fatalf("head base not passed to git: %v", seen)
	}

	seen = nil
	got, err = DiffForBaseWith(fakeGit(t, &seen), "staged")
	if err != nil || !strings.Contains(got, "diff-body") {
		t.Fatalf("staged: got=%q err=%v seen=%v", got, err, seen)
	}
	found = false
	for _, s := range seen {
		if s == "diff --no-color --cached" {
			found = true
		}
	}
	if !found {
		t.Fatalf("staged base not passed to git: %v", seen)
	}
}

func TestDiffForBaseRejectsFlagLikeBase(t *testing.T) {
	for _, bad := range []string{"--cached", "-x", "HEAD;rm -rf", "a b", "$(x)"} {
		if _, ok := NormalizeDiffBase(bad); ok {
			t.Errorf("base %q must be rejected", bad)
		}
	}
	if _, err := DiffForBaseWith(fakeGit(t, &[]string{}), "--output=/tmp/x"); err == nil {
		t.Error("flag-like base must error")
	}
}

func TestDiffForBaseExplicitRevision(t *testing.T) {
	args, ok := NormalizeDiffBase("HEAD~1")
	if !ok || strings.Join(args, " ") != "diff --no-color HEAD~1" {
		t.Fatalf("args=%v ok=%v", args, ok)
	}
	// Empty base delegates to DiffReport behavior.
	if args, ok := NormalizeDiffBase(""); !ok || args != nil {
		t.Fatalf("empty base args=%v ok=%v", args, ok)
	}
}
