package testutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// IsolateStorage configures isolated HOME and Reflect config/state/cache dirs for tests.
func IsolateStorage(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	IsolateStorageIn(t, root)
	return root
}

// InstallHermeticStorage gives package-level TestMain functions writable,
// isolated storage without overriding explicit caller configuration. The
// returned cleanup restores the environment and removes the temporary root. A
// test binary that a test starts as its helper uses the storage of that test.
func InstallHermeticStorage() (func(), error) {
	const installed = "REFLECT_TEST_STORAGE_INSTALLED"
	if os.Getenv(installed) != "" {
		return func() {}, nil
	}
	root, err := os.MkdirTemp("", "reflect-test-storage-")
	if err != nil {
		return nil, err
	}
	keys := []string{"HOME", "REFLECT_CONFIG_DIR", "REFLECT_STATE_DIR", "REFLECT_CACHE_DIR", "RELAY_CONFIG_DIR", installed}
	previous := make(map[string]string, len(keys))
	wasSet := make(map[string]bool, len(keys))
	for _, key := range keys {
		value, ok := os.LookupEnv(key)
		previous[key] = value
		wasSet[key] = ok
	}
	if err := errors.Join(os.Setenv("HOME", root), os.Setenv(installed, "1")); err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	for key, suffix := range map[string]string{
		"REFLECT_CONFIG_DIR": "config",
		"REFLECT_STATE_DIR":  "state",
		"REFLECT_CACHE_DIR":  "cache",
		"RELAY_CONFIG_DIR":   "relay-config",
	} {
		if _, ok := os.LookupEnv(key); !ok {
			if err := os.Setenv(key, filepath.Join(root, suffix)); err != nil {
				_ = os.RemoveAll(root)
				return nil, err
			}
		}
	}
	return func() {
		for _, key := range keys {
			if wasSet[key] {
				_ = os.Setenv(key, previous[key])
			} else {
				_ = os.Unsetenv(key)
			}
		}
		_ = os.RemoveAll(root)
	}, nil
}

// IsolateStorageIn configures isolated HOME and Reflect config/state/cache dirs rooted at root.
func IsolateStorageIn(t *testing.T, root string) {
	t.Helper()
	t.Setenv("HOME", root)
	storage.SetTestDirs(t, root)
}
