package session

import (
	"os"
	"testing"
)

// TestMain runs the package on the default JSONL backend whatever the caller's
// shell selects. Most tests inspect JSONL files on disk; tests for the SQLite
// and generation backends opt in with t.Setenv("REFLECT_SESSION_BACKEND", ...).
func TestMain(m *testing.M) {
	if err := os.Unsetenv("REFLECT_SESSION_BACKEND"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
