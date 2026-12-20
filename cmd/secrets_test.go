package cmd

import (
	"bytes"
	"os"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestSecretsAddListRenameRm(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	if err := os.MkdirAll(storage.ConfigDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// Store directly through the same path runSecrets uses, then
	// exercise list/rename/rm via the index helpers.
	if err := secretsStore().Set("secret:my-key", "hunter2"); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretsIndex([]string{"my-key"}); err != nil {
		t.Fatal(err)
	}
	names, err := readSecretsIndex()
	if err != nil || len(names) != 1 || names[0] != "my-key" {
		t.Fatalf("index = %v, %v", names, err)
	}
	// Rename through the command handler.
	var buf bytes.Buffer
	secretsCmd.SetOut(&buf)
	secretsCmd.SetErr(&buf)
	if err := runSecrets(secretsCmd, []string{"rename", "my-key", "renamed"}); err != nil {
		t.Fatal(err)
	}
	if v, err := secretsStore().Get("secret:renamed"); err != nil || v != "hunter2" {
		t.Fatalf("renamed value = %q, %v", v, err)
	}
	if v, _ := secretsStore().Get("secret:my-key"); v != "" {
		t.Fatalf("old secret still present: %q", v)
	}
	if err := runSecrets(secretsCmd, []string{"rm", "renamed"}); err != nil {
		t.Fatal(err)
	}
	names, err = readSecretsIndex()
	if err != nil || len(names) != 0 {
		t.Fatalf("index after rm = %v, %v", names, err)
	}
	if err := validateSecretName("bad name!"); err == nil {
		t.Fatal("expected invalid name error")
	}
	if err := validateSecretName("ok-name_1.2"); err != nil {
		t.Fatal(err)
	}
}
