package session

import (
	"path/filepath"
	"testing"
)

func TestIDElemKeepsValidIDsAndContainsOthers(t *testing.T) {
	for _, id := range []string{"abc", "exec-1796732028816-05bca90fd32f", "a.b", "a..b", "A_b-9"} {
		if err := ValidateID(id); err != nil {
			t.Fatalf("fixture %q should be valid: %v", id, err)
		}
		if got := idElem(id); got != id {
			t.Fatalf("idElem(%q) = %q, want the ID unchanged", id, got)
		}
	}
	parent := filepath.Join("state", "sessions")
	for _, id := range []string{"", ".", "..", "/", "../escape", "a/../../b", "/abs/path", `..\x`, "a/b"} {
		got := filepath.Join(parent, idElem(id))
		// Exactly one element directly inside parent: not parent itself, not above it.
		if rel, err := filepath.Rel(parent, got); err != nil || rel == "." || rel == ".." || filepath.Dir(rel) != "." {
			t.Fatalf("idElem(%q) escaped %s: %s", id, parent, got)
		}
	}
	// Input naming the parent itself must not alias a real session.
	for _, id := range []string{"", ".", "..", "/"} {
		if ValidateID(idElem(id)) == nil {
			t.Fatalf("idElem(%q) = %q is a valid session ID", id, idElem(id))
		}
	}
}
