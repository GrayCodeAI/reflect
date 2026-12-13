package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
)

func resetExtensionCmdFlags() {
	extensionsConsentListJSON = false
	for _, cmdFlag := range []struct {
		flags interface {
			Set(name, value string) error
		}
		name string
	}{
		{extensionsConsentCmd.Flags(), "json"},
		{extensionsConsentListCmd.Flags(), "json"},
		{extensionsConsentRevokeCmd.Flags(), "yes"},
		{extensionsConsentApproveCmd.Flags(), "yes"},
	} {
		_ = cmdFlag.flags.Set(cmdFlag.name, "false")
	}
}

func runExtensionsCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	resetExtensionCmdFlags()
	t.Cleanup(resetExtensionCmdFlags)
	buf := new(bytes.Buffer)
	rootCmd.SetOut(buf)
	rootCmd.SetErr(buf)
	rootCmd.SetArgs(args)
	err := rootCmd.Execute()
	return buf.String(), err
}

func TestExtensionsConsentCLI_ListAndRevoke(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv(extensionconsent.EnvMode, "enforce")
	t.Cleanup(func() { extensionsConsentListJSON = false })

	store := extensionconsent.Open("")
	for _, id := range []string{"plugin:zeta", "plugin:alpha"} {
		if err := store.Approve(id, []string{"tool:echo=cat"}); err != nil {
			t.Fatal(err)
		}
	}

	out, err := runExtensionsCmd(t, "extensions", "consent", "list")
	if err != nil {
		t.Fatalf("consent list: %v", err)
	}
	alpha, zeta := strings.Index(out, "plugin:alpha"), strings.Index(out, "plugin:zeta")
	if alpha < 0 || zeta < 0 || alpha > zeta {
		t.Fatalf("consent list must show both IDs sorted:\n%s", out)
	}

	out, err = runExtensionsCmd(t, "extensions", "consent", "revoke", "plugin:alpha", "--yes")
	if err != nil {
		t.Fatalf("consent revoke: %v (%s)", err, out)
	}
	records, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := records["plugin:alpha"]; ok {
		t.Fatal("revoked ID still in consent store")
	}
	if _, ok := records["plugin:zeta"]; !ok {
		t.Fatal("revoke removed an unrelated consent")
	}

	// Revoking an unknown ID is an error, not a silent success.
	if _, err := runExtensionsCmd(t, "extensions", "consent", "revoke", "plugin:missing", "--yes"); err == nil {
		t.Fatal("revoke of unknown ID should fail")
	}

	// Bare `extensions consent` lists, like `consent list`.
	out, err = runExtensionsCmd(t, "extensions", "consent")
	if err != nil {
		t.Fatalf("bare consent list: %v", err)
	}
	if strings.Contains(out, "plugin:alpha") || !strings.Contains(out, "plugin:zeta") {
		t.Fatalf("bare consent list mismatch:\n%s", out)
	}
}
