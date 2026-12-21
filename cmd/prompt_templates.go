package cmd

import (
	"os"

	"github.com/GrayCodeAI/reflect/internal/prompttemplates"
)

// expandPromptTemplate resolves a leading /name invocation to a prompt
// template and returns the expanded prompt. It returns ok=false when the
// text is not a template invocation, so the caller falls back to slash
// command dispatch. Built-in slash commands win over templates of the
// same name: only names not registered in subcommandRegistry expand.
func expandPromptTemplate(text string) (string, bool) {
	cwd, _ := os.Getwd()
	return prompttemplates.ExpandInvocation(cwd, text, func(name string) bool {
		_, ok := subcommandRegistry.Lookup(name)
		return ok
	})
}
