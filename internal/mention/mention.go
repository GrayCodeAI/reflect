// Package mention implements @-prefixed file mentions in prompt input,
// enabling users to reference project files that get auto-included as context.
package mention

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// mentionRe matches @-prefixed file paths in input text.
// Supports @path/to/file.go and @"path with spaces/file.go" forms.
var mentionRe = regexp.MustCompile(`@"([^"]+)"|@([^\s,;:!?]+)`)

// ParseResult holds the output of parsing mentions from input.
type ParseResult struct {
	CleanInput     string   // Input with mentions removed
	MentionedFiles []string // Resolved file paths
	RawMentions    []string // Original mention strings as typed
}

// ParseMentions extracts @-prefixed file mentions from the input string.
// Returns the cleaned input (without mention tokens) and the list of mentioned file paths.
func ParseMentions(input string, projectRoot string) ParseResult {
	matches := mentionRe.FindAllStringSubmatchIndex(input, -1)
	if len(matches) == 0 {
		return ParseResult{CleanInput: input}
	}

	var result ParseResult
	var cleanParts []string
	lastEnd := 0

	for _, match := range matches {
		// Add text before this match.
		cleanParts = append(cleanParts, input[lastEnd:match[0]])

		// Extract the file path (group 1 for quoted, group 2 for unquoted).
		var path string
		if match[2] >= 0 && match[3] >= 0 {
			path = input[match[2]:match[3]]
		} else if match[4] >= 0 && match[5] >= 0 {
			path = input[match[4]:match[5]]
		}

		if path != "" {
			result.RawMentions = append(result.RawMentions, path)
			resolved := resolvePath(path, projectRoot)
			if resolved != "" {
				result.MentionedFiles = append(result.MentionedFiles, resolved)
			}
		}

		lastEnd = match[1]
	}
	cleanParts = append(cleanParts, input[lastEnd:])
	result.CleanInput = strings.TrimSpace(strings.Join(cleanParts, ""))

	return result
}

// resolvePath resolves a mentioned path relative to the project root.
func resolvePath(path string, projectRoot string) string {
	if filepath.IsAbs(path) {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		return ""
	}

	// Try relative to project root.
	full := filepath.Join(projectRoot, path)
	if _, err := os.Stat(full); err == nil {
		return full
	}

	// Try glob match.
	matches, err := filepath.Glob(filepath.Join(projectRoot, "**", path))
	if err == nil && len(matches) > 0 {
		return matches[0]
	}

	// Return the path as-is if it looks reasonable (user might add it later).
	return filepath.Join(projectRoot, path)
}
