package cmd

import (
	"fmt"
	"strings"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/reflecterr"
)

// friendlyErrorMessage tells the user of the interface what went wrong: the kind
// of failure, the provider's own words and what helps.
func friendlyErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	what, advice, _ := strings.Cut(reflecterr.ClassifyErrorMessage(err), "\n")
	if strings.HasPrefix(what, "Model not found") {
		one, another := reflectconfig.ExampleModelHints()
		advice = fmt.Sprintf("  Examples: %s, %s\n%s", one, another, advice)
	}
	lines := []string{what}
	if reason := reflecterr.Reason(err.Error()); reason != what && !strings.HasPrefix(reason, "error_only_reasoning") {
		lines = append(lines, "  "+reason)
	}
	if advice != "" {
		lines = append(lines, advice)
	}
	return strings.Join(lines, "\n")
}
