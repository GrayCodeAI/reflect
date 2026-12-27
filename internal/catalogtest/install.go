package catalogtest

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

//go:embed testdata/minimal_v1.json
var minimalCatalogJSON []byte

var (
	globalOnce sync.Once
	globalPath string
)

// InstallGlobal writes the test catalog to a temp file and sets RELAY_MODEL_CATALOG_PATH.
// Call from TestMain; returns cleanup to unset env.
func InstallGlobal() (cleanup func()) {
	globalOnce.Do(func() {
		dir, err := os.MkdirTemp("", "reflect-catalog-*")
		if err != nil {
			// In TestMain, we can't use t.Fatal, so log and exit.
			// This is a test helper, so panicking is acceptable but we'll use a clearer message.
			panic("catalogtest: failed to create temp dir: " + err.Error())
		}
		globalPath = filepath.Join(dir, "model_catalog.json")
		if err := os.WriteFile(globalPath, minimalCatalogJSON, 0o600); err != nil {
			panic("catalogtest: failed to write catalog: " + err.Error())
		}
		_ = os.Setenv("RELAY_MODEL_CATALOG_PATH", globalPath)
	})
	return func() {
		_ = os.Unsetenv("RELAY_MODEL_CATALOG_PATH")
	}
}

// Install sets RELAY_MODEL_CATALOG_PATH for a single test (per-test temp file).
func Install(t testing.TB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model_catalog.json")
	if err := os.WriteFile(path, minimalCatalogJSON, 0o600); err != nil {
		t.Fatalf("catalogtest: failed to write catalog: %v", err)
	}
	t.Setenv("RELAY_MODEL_CATALOG_PATH", path)
}

// ForgetPrices leaves only the id of the given models in the catalog of
// InstallGlobal until the test ends, as after discovery from a provider that
// lists nothing else.
func ForgetPrices(t testing.TB, models ...string) {
	t.Helper()
	var catalog map[string]any
	if err := json.Unmarshal(minimalCatalogJSON, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, id := range models {
		model, ok := catalog["models"].(map[string]any)[id].(map[string]any)
		if !ok {
			t.Fatalf("catalogtest: no model %q", id)
		}
		delete(model, "context_window")
		offerings, ok := catalog["offerings"].([]any)
		if !ok {
			t.Fatal("catalogtest: offerings is not a list")
		}
		for _, offering := range offerings {
			if offering, ok := offering.(map[string]any); ok && offering["canonical_model_id"] == id {
				offering["pricing"] = map[string]any{"status": "unknown"}
			}
		}
	}
	data, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.WriteFile(globalPath, minimalCatalogJSON, 0o600); err != nil {
			t.Error(err)
		}
	})
}
