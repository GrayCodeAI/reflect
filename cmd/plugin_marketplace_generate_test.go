package cmd

import (
	"bytes"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/flags"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestMarketplaceGenerateCommandRoundTrip(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	flags.ResetForTest()
	t.Cleanup(flags.ResetForTest)
	flags.SetForTest(flags.EnvMarketplace, true)
	root := t.TempDir()
	t.Chdir(root)
	repo := filepath.Join(root, "checkout")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	const metadata = `{"name":"Notes","version":"2.3.1","description":"Team’s notes","commands":[{"name":"notes"}]}`
	source := filepath.Join(repo, "plugin.json")
	if err := os.WriteFile(source, []byte(metadata), 0o600); err != nil {
		t.Fatal(err)
	}
	// The installer's actual clone is rewritten to our committed fixture. All network transports are disabled.
	const remote = "https://example.invalid/team/notes.git"
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	fileURL := &url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(repo), "/")}
	t.Setenv("GIT_CONFIG_KEY_0", "url."+fileURL.String()+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", remote)
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", remote},
		{"add", "plugin.json"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v, %s", args[0], err, out)
		}
	}

	second := filepath.Join(root, "other")
	if err := plugin.WriteManifestV2(second, &plugin.ManifestV2{Name: "alpha", Version: "1.0.0", Repository: "team/alpha"}); err != nil {
		t.Fatal(err)
	}
	execute := func(args ...string) (string, error) {
		cmd := newPluginMarketplaceGenerateCmd()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(t.Context())
		return buf.String(), err
	}
	want, err := execute(repo, second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execute(second, source, "-o", "index.json"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("index.json")
	if err != nil || string(got) != want {
		t.Fatalf("regeneration changed bytes: %v\n%s\n%s", err, got, want)
	}
	if err := plugin.AddSource("team", "./index.json"); err != nil {
		t.Fatal(err)
	}
	client := plugin.NewMarketplaceClient()
	list, err := client.FetchAll()
	if err != nil || len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "Notes" {
		t.Fatalf("listing: %+v, %v", list, err)
	}
	found, err := client.Find("notes")
	if err != nil || found.Repo != remote || found.Version != "2.3.1" || found.Description != "Team’s notes" {
		t.Fatalf("find: %+v, %v", found, err)
	}
	installed, err := client.Install(*found)
	if err != nil {
		t.Fatal(err)
	}
	m, err := plugin.LoadManifest(installed)
	if err != nil || m.Name != found.Name || m.Version != found.Version || len(m.Commands) != 1 || m.Commands[0].Name != "notes" {
		t.Fatalf("installed package: %+v, %v", m, err)
	}

	if _, err := execute(repo, repo, "-o", "index.json"); err == nil {
		t.Fatal("duplicate package accepted")
	}
	if data, err := os.ReadFile("index.json"); err != nil || string(data) != want {
		t.Fatalf("failed generation changed index: %s, %v", data, err)
	}
	if _, err := execute(repo, "-o", source); err == nil {
		t.Fatal("overwrote input plugin.json")
	}
	if _, err := execute(second, "-o", "index.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Find("Notes"); err == nil {
		t.Fatal("local index served stale entry")
	}
	if help, err := execute("--help"); err != nil || !strings.Contains(help, "--output") {
		t.Fatalf("help: %v, %s", err, help)
	}
	if cmd, _, err := rootCmd.Find([]string{"plugin", "marketplace", "generate"}); err != nil || cmd.Name() != "generate" {
		t.Fatalf("command registration: %v, %v", cmd, err)
	}
}
