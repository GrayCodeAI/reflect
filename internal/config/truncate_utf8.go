package config

import "github.com/GrayCodeAI/reflect/internal/toolsafety"

// truncateToUTF8Boundary returns s cut to at most n bytes, snapped back
// to a UTF-8 rune boundary. The implementation lives in toolsafety
// (TruncateToUTF8Boundary) so config, engine, and tool share one helper;
// toolsafety does not import config, so this delegation is acyclic. See
// docs/plans/top20-improve7-batch-c.md.
func truncateToUTF8Boundary(s string, n int) string {
	return toolsafety.TruncateToUTF8Boundary(s, n)
}
