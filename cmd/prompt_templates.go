package cmd

import (
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/prompttemplates"
)

// expandPromptTemplate resolves a leading /name invocation to a prompt
// template and returns the expanded prompt. It returns ok=false when the
// text is not a template invocation, so the caller falls back to slash
// command dispatch. Built-in slash commands win over templates of the
// same name: only names not registered in subcommandRegistry expand.
func expandPromptTemplate(text string) (string, bool) {
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	rest := strings.TrimSpace(text[1:])
	if rest == "" {
		return "", false
	}
	name, args, _ := strings.Cut(rest, " ")
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	if _, ok := subcommandRegistry.Lookup(name); ok {
		return "", false
	}
	cwd, _ := os.Getwd()
	t, ok := prompttemplates.Get(cwd, name)
	if !ok {
		return "", false
	}
	var argList []string
	if strings.TrimSpace(args) != "" {
		argList = strings.Fields(args)
	}
	return prompttemplates.Expand(t, argList), true
}
