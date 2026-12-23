package permissions

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	// commandPrefixRe matches words that run the command after them.
	commandPrefixRe = regexp.MustCompile(`^(?:[({!\\]\s*|(?:if|then|elif|else|while|until|do|time|nohup|command|builtin|xargs|timeout|nice|stdbuf|env)(?:\s+(?:-\S+|\d+[smhd]?|\{\}))*\s+)+`)
	// gitGlobalFlagsRe matches git's options in front of the subcommand.
	gitGlobalFlagsRe = regexp.MustCompile(`^git(?:\s+(?:(?:-C|-c|--git-dir|--work-tree|--namespace)\s+(?:"[^"]*"|'[^']*'|[^\s"'])+|-\S+))+\s+`)
	shellScriptRe    = regexp.MustCompile(`(?s)^(?:\S*/)?(?:bash|sh|zsh|dash|ksh|fish)\s+(?:\S+\s+)*?-\w*c\s+(.*)$`)
	// harmlessCommandRe matches commands that only print a text or a result.
	harmlessCommandRe = regexp.MustCompile(`^(echo|true|pwd)(\s|$)`)
)

func isShellTool(toolName string) bool {
	return toolName == "Bash" || toolName == "PowerShell"
}

// shellText makes a PowerShell text readable for shellCommands: its paths use
// backslashes, which do not escape anything there.
func shellText(toolName, text string) string {
	if toolName == "PowerShell" {
		return strings.ReplaceAll(text, `\`, "/")
	}
	return text
}

// DenyRuleMatches reports whether a deny pattern hits an action. For a shell
// line that is the line itself or any command it runs: "Bash(git push *)" also
// stops "cd app && FOO=1 git -C . push origin".
func DenyRuleMatches(toolName, pattern, identity string) bool {
	if !isShellTool(toolName) {
		return nameMatches(pattern, identity, false)
	}
	pattern = shellText(toolName, pattern)
	forms := CommandForms(toolName, identity)
	if toolName == "PowerShell" {
		pattern = strings.ToLower(pattern)
		for i := range forms {
			forms[i] = strings.ToLower(forms[i])
		}
	}
	// A slash ends no word of a command, so * may cross it here.
	crossing := strings.ReplaceAll(pattern, "/", "\x00")
	return slices.ContainsFunc(forms, func(form string) bool {
		matched, _ := path.Match(crossing, strings.ReplaceAll(form, "/", "\x00"))
		return matched || grantMatchPattern(pattern, form)
	})
}

// CommandForms returns the texts a deny rule has to look at: the whole line,
// every command it runs, and each of those without assignments, wrappers and
// options in front of what it really runs. Other tools have one form.
func CommandForms(toolName, line string) []string {
	if !isShellTool(toolName) {
		return []string{line}
	}
	return appendCommandForms([]string{line}, shellText(toolName, line))
}

func appendCommandForms(forms []string, line string) []string {
	for _, command := range shellCommands(line) {
		if command.text == "" {
			continue
		}
		bare := bareCommand(command.text)
		forms = append(forms, command.text, bare)
		script := shellScriptRe.FindStringSubmatch(command.text)
		if script == nil {
			script = shellScriptRe.FindStringSubmatch(bare)
		}
		if script != nil {
			forms = appendCommandForms(forms, stripQuotes(strings.TrimSpace(script[1])))
		}
	}
	return forms
}

func bareCommand(command string) string {
	for size := len(command) + 1; len(command) < size; {
		size = len(command)
		command = gitGlobalFlagsRe.ReplaceAllString(commandPrefixRe.ReplaceAllString(command, ""), "git ")
		command = NewCanonicalizer().canonicalizeSingle(command)
	}
	return command
}

// HarmlessCommand reports whether a command only prints or filters text, so
// that a rule for the command next to it is enough.
func HarmlessCommand(command string) bool {
	return harmlessCommandRe.MatchString(command) || safeFilterRe.MatchString(command)
}

// AllowRulesMatch reports whether allow patterns cover an action. In a shell
// line every command needs a matching pattern, so "Bash(git *)" does not allow
// "git status; npm publish".
func AllowRulesMatch(toolName string, patterns []string, identity string) bool {
	if !isShellTool(toolName) {
		return slices.ContainsFunc(patterns, func(pattern string) bool {
			return grantMatchPattern(pattern, identity)
		})
	}
	covered := false
	for _, command := range shellCommands(shellText(toolName, identity)) {
		switch {
		case slices.ContainsFunc(patterns, func(pattern string) bool {
			return grantMatchPattern(shellText(toolName, pattern), command.text)
		}):
			covered = true
		case !HarmlessCommand(command.text) || !command.piped && !harmlessCommandRe.MatchString(command.text):
			return slices.Contains(patterns, strings.TrimSpace(identity))
		}
	}
	return covered
}
