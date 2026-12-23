package cmd

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/GrayCodeAI/reflect/internal/reflecterr"
)

// The provider's own words often are the only thing that helps.
func TestTheInterfaceShowsTheProvidersWords(t *testing.T) {
	for reason, want := range map[string][]string{
		"openai: Your organization must be verified to use this model (HTTP 403, request req_1)": {"Access denied", "must be verified to use this model (HTTP 403, request req_1)", "/config"},
		"openai: tools.0.name: string does not match pattern (HTTP 400)":                         {"refused the request", "tools.0.name: string does not match pattern"},
		`model "nonsense" is not in catalog`:                                                     {"Model not found", `"nonsense"`, "Examples: ", "/model"},
		"file not found: x":                                                                      {"file not found: x"},
	} {
		got := friendlyErrorMessage(errors.New(reason))
		for _, part := range want {
			if !strings.Contains(got, part) {
				t.Errorf("%s\nis shown as\n%s\nwithout %q", reason, got, part)
			}
		}
	}
	if got := friendlyErrorMessage(errors.New("something odd")); got != "something odd" {
		t.Errorf("an unknown error is shown as %q", got)
	}
}

// Nobody can follow the advice to use a command that doesn't exist.
func TestErrorsNameRealCommands(t *testing.T) {
	source, err := os.ReadFile("../internal/reflecterr/classify.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`(?:with|Use|use|try|Try|Run|or) /([a-z-]+)`).FindAllSubmatch(source, -1) {
		if _, ok := subcommandRegistry.Lookup(string(m[1])); !ok {
			t.Errorf("a message names /%s, which doesn't exist", m[1])
		}
	}
	shell := regexp.MustCompile(`reflect ([a-z]+(?: [a-z]+)?)`).FindAllSubmatch(source, -1)
	if len(shell) == 0 {
		t.Fatal("no hint names a command")
	}
	for _, m := range shell {
		words := strings.Fields(string(m[1]))
		found, rest, err := rootCmd.Find(words)
		if err != nil || found == rootCmd || found.HasSubCommands() && len(rest) > 0 {
			t.Errorf("a hint names %q, which doesn't exist", "reflect "+string(m[1]))
		}
	}
}

// A script that sees 2 has a mistake in its command, not a problem to wait for.
func TestWrongFlagsAndArgumentsHaveTheirOwnExitCode(t *testing.T) {
	markUsageErrors()
	for _, args := range [][]string{
		{"exec", "--nonsense", "hello"},
		{"exec", "--output-format", "nonsense", "hello"},
		{"exec"},
		{"exec", "one", "two"},
		{"login", "openai", "anthropic"},
		{"--output-format", "nonsense", "-p", "hello"},
	} {
		command, rest, err := rootCmd.Find(args)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { outputFormat, printMode, execOutputFormat = "text", false, "text" })
		if err := run(command, rest); reflecterr.ExitUsage != codeOf(err) {
			t.Errorf("reflect %s: %v (code %d), want code 2", strings.Join(args, " "), err, codeOf(err))
		}
	}
}

func run(command *cobra.Command, args []string) error {
	if err := command.ParseFlags(args); err != nil {
		return command.FlagErrorFunc()(command, err)
	}
	args = command.Flags().Args()
	if err := command.ValidateArgs(args); err != nil {
		return err
	}
	return command.RunE(command, args)
}

func codeOf(err error) int {
	var exit *ExitCodeError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return reflecterr.ClassifyExitCode(err)
}

func TestTheTerminalLog(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(terminalLog{out: &out})
	log.Info("nobody needs this")
	log.With("server", "docs").Warn("MCP server did not load", "error", errors.New("exit status 1"))
	log.LogAttrs(context.Background(), slog.LevelError, "it is broken")
	want := "warning: MCP server did not load server=docs error=\"exit status 1\"\nerror: it is broken\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}
