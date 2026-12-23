package tool

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// The checks of a shell command read its text. That is no use for a command
// that runs something else than its text shows, so such a command runs only
// after a person has approved it.

const (
	// commandStart is where the shell takes the next word for a command. A
	// quote counts, because the string may be a script for another shell.
	commandStart = "(?:^|[;&|(){}\\n!\"'`]|\\b(?:if|then|elif|else|while|until|do|time|command|builtin)\\b(?:\\s+-\\S+)*)\\s*(?:\\w+=\\S*\\s+)*"
	wordStart    = "(?:^|[\\s;&|(){}\"'`])"
)

var (
	arithmeticRe  = regexp.MustCompile(`\$\(\([\w\s$+\-*/%<>=!&|^~?:,]*\)\)`)
	approvalRules = []struct {
		found        *regexp.Regexp
		what, advice string
	}{
		{
			regexp.MustCompile("\\$\\(|`"),
			"command substitution", "Run the inner command first and put its output into this one",
		},
		{
			regexp.MustCompile(`<\(|>\(|(?:^|[\s;&|])=\(`),
			"process substitution", "Write the output to a file first",
		},
		{
			regexp.MustCompile(commandStart + `(?:eval|exec)\s`),
			"eval or exec", "Run the command itself",
		},
		{
			regexp.MustCompile(`(?:^|[^|])\|&?\s*(?:(?:\S*/)?(?:env|command|nohup|nice|time|exec)\s+(?:-\S+\s+|\w+=\S*\s+)*)?["']?(?:\S*/)?(?:ba|z|da|k|fi|c|tc|a)?sh(?:[^\w.-]|$)`),
			"a pipe into a shell", "Save the script to a file and read it before it runs",
		},
		{
			regexp.MustCompile(wordStart + `(?:sudo|doas)\s|` + wordStart + `su\s+-`),
			"a command with other rights", "Do without it, or tell the user what to run",
		},
	}
)

// needsApproval says what a command contains that somebody has to approve, and
// what to do instead. Both are empty for all other commands.
func needsApproval(command string) (what, advice string) {
	if ExploreBashAllowed(command) == nil {
		return "", "" // it only reads, whatever words it looks for
	}
	text := strings.ToLower(arithmeticRe.ReplaceAllString(command, "0"))
	for _, rule := range approvalRules {
		if rule.found.MatchString(text) {
			return rule.what, rule.advice
		}
	}
	return "", ""
}

// checkApproval refuses a command that needs an approval and has none.
func checkApproval(ctx context.Context, command string) error {
	what, advice := needsApproval(command)
	if what == "" || approvedByUser(ctx, command) {
		return nil
	}
	return fmt.Errorf("blocked: %s runs only after the user has approved the command, and nobody was asked. %s", what, advice)
}

// approvedByUser reports whether a person has approved this very command.
func approvedByUser(ctx context.Context, command string) bool {
	tc := GetToolContext(ctx)
	return tc != nil && strings.TrimSpace(tc.ApprovedCommand) != "" &&
		strings.TrimSpace(tc.ApprovedCommand) == strings.TrimSpace(command)
}
