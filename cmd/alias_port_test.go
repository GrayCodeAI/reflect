package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestAgentsUnpackWritesTemplates(t *testing.T) {
	dir := t.TempDir()
	agentsDir = dir
	agentsForce = false
	defer func() { agentsDir = "" }()
	var buf bytes.Buffer
	agentsCmd.SetOut(&buf)
	agentsCmd.SetErr(&buf)
	if err := runAgentsUnpack(agentsCmd); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"reviewer.md", "researcher.md", "fixer.md"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	buf.Reset()
	if err := runAgentsUnpack(agentsCmd); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("3 skipped")) {
		t.Fatalf("expected skip on second unpack, got %q", buf.String())
	}
}

func TestSSHHostsRoundTrip(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	if err := os.MkdirAll(storage.ConfigDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sshHostFlag, sshUser, sshPort, sshKey, sshDesc, sshScope = "example.com", "deploy", 2222, "", "prod", ""
	defer func() {
		sshHostFlag, sshUser, sshPort, sshKey, sshDesc, sshScope = "", "", 0, "", "", ""
	}()
	var buf bytes.Buffer
	sshCmd.SetOut(&buf)
	sshCmd.SetErr(&buf)
	if err := runSSH(sshCmd, []string{"add", "web"}); err != nil {
		t.Fatal(err)
	}
	hosts, err := loadSSHHosts()
	if err != nil || len(hosts) != 1 || hosts[0].Name != "web" || hosts[0].Port != 2222 {
		t.Fatalf("hosts = %+v, %v", hosts, err)
	}
	if err := runSSH(sshCmd, []string{"remove", "web"}); err != nil {
		t.Fatal(err)
	}
	hosts, err = loadSSHHosts()
	if err != nil || len(hosts) != 0 {
		t.Fatalf("hosts after remove = %+v, %v", hosts, err)
	}
	if err := runSSH(sshCmd, []string{"remove", "web"}); err == nil {
		t.Fatal("expected error removing missing host")
	}
}

func TestSessionIDFromJSONL(t *testing.T) {
	id, err := sessionIDFromJSONL([]byte("{\"id\":\"abc-123\"}\n{\"role\":\"user\"}\n"))
	if err != nil || id != "abc-123" {
		t.Fatalf("got %q, %v", id, err)
	}
	if _, err := sessionIDFromJSONL([]byte("{\"model\":\"m\"}\n")); err == nil {
		t.Fatal("expected error for missing id")
	}
}

func TestPrintAuthStatus(t *testing.T) {
	var buf bytes.Buffer
	authCmd.SetOut(&buf)
	authCmd.SetErr(&buf)
	old := authJSON
	defer func() { authJSON = old }()
	authJSON = false
	if err := printAuthStatus(authCmd, []authStatusRow{
		{Provider: "anthropic", Status: gateway.CredentialStatus{Configured: true, Masked: "sk-ant-…"}},
		{Provider: "openai", Status: gateway.CredentialStatus{}},
	}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("anthropic")) || !bytes.Contains(buf.Bytes(), []byte("configured")) {
		t.Fatalf("output = %q", buf.String())
	}
}

func TestReadZipEntryMissing(t *testing.T) {
	_, err := readZipEntry(filepath.Join(t.TempDir(), "nope.zip"), "session.jsonl")
	if err == nil {
		t.Fatal("expected error for missing archive")
	}
}

func TestInstallLocalPathCheck(t *testing.T) {
	// install falls through to GitHub for non-directories; verify the
	// local-directory branch dispatches to plugin.Install via a
	// directory without a manifest (expect an error, not a hang).
	dir := t.TempDir()
	if err := installLocalPlugin(installCmd, dir); err == nil {
		t.Fatal("expected error for directory without plugin.json")
	}
}
