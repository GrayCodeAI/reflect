package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/reflecterr"
	"github.com/spf13/cobra"
)

func TestLoginAsksForTheKeyInATerminal(t *testing.T) {
	setUpProviders(t)
	promptable(t, true, " sk-synthetic-0123456789abcdefghij \n")
	var out bytes.Buffer
	command := &cobra.Command{}
	command.SetOut(&out)
	command.SetErr(&out)
	if err := runLogin(command, []string{"openai"}); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, "not shown") || !strings.Contains(text, "Stored credential for openai") || strings.Contains(text, "sk-synthetic") {
		t.Errorf("login says %q", text)
	}
	promptable(t, true, "")
	if err := runLogin(command, []string{"openai"}); codeOf(err) != reflecterr.ExitUsage {
		t.Errorf("an empty key: %v", err)
	}
}
