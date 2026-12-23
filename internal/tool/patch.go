package tool

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// PatchParser holds parsed file patches from a structured patch input.
type PatchParser struct {
	patches []FilePatch
}

// FilePatch represents modifications to a single file.
type FilePatch struct {
	Path     string
	Hunks    []Hunk
	IsNew    bool // true if creating a new file
	IsDelete bool // true if deleting file
}

// Hunk represents a single change within a file, anchored by context lines.
type Hunk struct {
	ContextBefore string   // line(s) before the change for anchoring
	ContextAfter  string   // line(s) after the change for anchoring
	OldLines      []string // lines to remove (without the leading "- ")
	NewLines      []string // lines to add (without the leading "+ ")
}

// ParsePatch parses a structured patch in the *** Begin Patch format.
func ParsePatch(input string) (*PatchParser, error) {
	lines := strings.Split(input, "\n")
	parser := &PatchParser{}

	i := 0
	// Find the beginning of the patch
	for i < len(lines) {
		if strings.TrimSpace(lines[i]) == "*** Begin Patch" {
			i++
			break
		}
		i++
	}
	if i >= len(lines) {
		return nil, fmt.Errorf("patch missing '*** Begin Patch' marker")
	}

	for i < len(lines) {
		line := strings.TrimSpace(lines[i])
		if line == "*** End Patch" {
			break
		}

		var fp FilePatch
		switch {
		case strings.HasPrefix(line, "*** Update File:"):
			fp.Path = strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:"))
			i++
		case createsFile(line):
			_, path, _ := strings.Cut(line, ":")
			fp.Path = strings.TrimSpace(path)
			fp.IsNew = true
			i++
		case strings.HasPrefix(line, "*** Delete File:"):
			fp.Path = strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:"))
			fp.IsDelete = true
			i++
			parser.patches = append(parser.patches, fp)
			continue
		default:
			return nil, fmt.Errorf("unexpected line at position %d: %q", i, lines[i])
		}

		// Parse hunks for this file
		for i < len(lines) {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "*** End Patch" ||
				strings.HasPrefix(trimmed, "*** Update File:") ||
				createsFile(trimmed) ||
				strings.HasPrefix(trimmed, "*** Delete File:") {
				break
			}

			// Expect a context line marker: @@@ ... @@@
			if strings.HasPrefix(trimmed, "@@@") && strings.HasSuffix(trimmed, "@@@") {
				hunk := Hunk{}
				// Extract context before
				contextBefore := strings.TrimSpace(trimmed[3 : len(trimmed)-3])
				hunk.ContextBefore = contextBefore
				i++

				// Parse old/new lines until we hit another @@@ or end
				for i < len(lines) {
					l := lines[i]
					lt := strings.TrimSpace(l)
					if strings.HasPrefix(lt, "@@@") && strings.HasSuffix(lt, "@@@") {
						// This is the context after marker
						contextAfter := strings.TrimSpace(lt[3 : len(lt)-3])
						hunk.ContextAfter = contextAfter
						i++
						break
					}
					if lt == "*** End Patch" ||
						strings.HasPrefix(lt, "*** Update File:") ||
						createsFile(lt) ||
						strings.HasPrefix(lt, "*** Delete File:") {
						break
					}

					if strings.HasPrefix(l, "- ") {
						hunk.OldLines = append(hunk.OldLines, l[2:])
					} else if strings.HasPrefix(l, "+ ") {
						hunk.NewLines = append(hunk.NewLines, l[2:])
					} else if l == "-" {
						// empty old line (just a dash with no trailing content)
						hunk.OldLines = append(hunk.OldLines, "")
					} else if l == "+" {
						// empty new line (just a plus with no trailing content)
						hunk.NewLines = append(hunk.NewLines, "")
					} else {
						// Unrecognized line inside a hunk; skip or treat as error
						return nil, fmt.Errorf("unexpected line in hunk at position %d: %q", i, l)
					}
					i++
				}

				fp.Hunks = append(fp.Hunks, hunk)
			} else {
				// For new files, lines without prefix are content lines
				if fp.IsNew {
					start := i
					for i < len(lines) {
						lt := strings.TrimSpace(lines[i])
						if lt == "*** End Patch" ||
							strings.HasPrefix(lt, "*** Update File:") ||
							createsFile(lt) ||
							strings.HasPrefix(lt, "*** Delete File:") {
							break
						}
						i++
					}
					if content := newFileLines(lines[start:i]); len(content) > 0 {
						fp.Hunks = append(fp.Hunks, Hunk{NewLines: content})
					}
				} else {
					return nil, fmt.Errorf("expected @@@ context marker at position %d, got: %q", i, lines[i])
				}
			}
		}

		parser.patches = append(parser.patches, fp)
	}

	if len(parser.patches) == 0 {
		return nil, fmt.Errorf("no file patches found in input")
	}

	return parser, nil
}

// newFileLines returns the lines of a new file from its part of a patch. They
// start with "+ ", with "+" alone as in the patches of other agents, or with
// nothing.
func newFileLines(part []string) []string {
	for len(part) > 0 && part[len(part)-1] == "" {
		part = part[:len(part)-1]
	}
	prefix := ""
	for _, candidate := range []string{"+ ", "+"} {
		if prefix == "" && !slices.ContainsFunc(part, func(line string) bool {
			return line != "" && line != "+" && !strings.HasPrefix(line, candidate)
		}) {
			prefix = candidate
		}
	}
	content := make([]string, len(part))
	for i, line := range part {
		if line != "+" || prefix == "" {
			content[i] = strings.TrimPrefix(line, prefix)
		}
	}
	return content
}

// createsFile reports whether a line starts a new file. Models also know the
// patches of other agents, which say "Add".
func createsFile(line string) bool {
	return strings.HasPrefix(line, "*** Create File:") || strings.HasPrefix(line, "*** Add File:")
}

// Patches returns the parsed file patches.
func (p *PatchParser) Patches() []FilePatch {
	return p.patches
}

// Apply applies a single FilePatch to disk. It is for callers without a tool
// call, such as tests.
func Apply(patch *FilePatch) error {
	if reason := IsSensitivePath(patch.Path); reason != "" {
		return fmt.Errorf("blocked: %s", reason)
	}
	tx := NewTransaction()
	if err := addPatch(tx, *patch); err != nil {
		return err
	}
	return tx.Commit()
}

// addPatch adds what a patch does to its file to tx. Nothing is written yet, so
// a patch that doesn't fit changes nothing.
func addPatch(tx *Transaction, patch FilePatch) error {
	switch {
	case patch.IsDelete:
		return tx.AddDelete(patch.Path)
	case patch.IsNew:
		var lines []string
		for _, h := range patch.Hunks {
			lines = append(lines, h.NewLines...)
		}
		return tx.AddCreate(patch.Path, []byte(strings.Join(lines, "\n")+"\n"), 0)
	}
	// A second part for the same file continues where the first one ended.
	for i := range tx.Operations {
		if op := &tx.Operations[i]; op.Path == patch.Path && op.Type != "delete" {
			content, err := patch.apply(string(op.Content))
			op.Content = []byte(content)
			return err
		}
	}
	data, err := os.ReadFile(patch.Path)
	if err != nil {
		return fmt.Errorf("cannot read file %s: %w", patch.Path, err)
	}
	content, err := patch.apply(string(data))
	if err != nil {
		return err
	}
	return tx.AddModify(patch.Path, []byte(content))
}

// apply returns content with the hunks of the patch.
func (p FilePatch) apply(content string) (string, error) {
	type place struct {
		start, end int
		lines      []string
	}
	lines := strings.Split(content, "\n")
	places := make([]place, 0, len(p.Hunks))
	for _, h := range p.Hunks {
		start, end, err := findHunkLocation(lines, h)
		if err != nil {
			return "", fmt.Errorf("in file %s: %w", p.Path, err)
		}
		places = append(places, place{start, end, h.NewLines})
	}
	// From the last one to the first, so the line numbers stay right.
	slices.SortStableFunc(places, func(a, b place) int { return cmp.Compare(a.start, b.start) })
	for i, at := range slices.Backward(places) {
		if i > 0 && places[i-1].end > at.start {
			return "", fmt.Errorf("in file %s: two hunks change the same lines", p.Path)
		}
		lines = slices.Concat(lines[:at.start], at.lines, lines[at.end:])
	}
	return strings.Join(lines, "\n"), nil
}

// ApplyAll applies all patches, or none if one of them fails, and returns the
// paths of the files.
func (p *PatchParser) ApplyAll(ctx context.Context) ([]string, error) {
	tx := NewTransaction()
	var modified []string
	for i := range p.patches {
		patch := &p.patches[i]
		var err error
		if patch.Path, err = editPath(ctx, patch.Path); err != nil {
			return nil, err
		}
		if err := addPatch(tx, *patch); err != nil {
			return nil, fmt.Errorf("nothing was changed: %w", err)
		}
		if !slices.Contains(modified, patch.Path) {
			modified = append(modified, patch.Path)
		}
	}
	if err := tx.commitFor(ctx); err != nil {
		return nil, err
	}
	return modified, nil
}

// findHunkLocation locates where a hunk should be applied within the file lines.
// It returns the start (inclusive) and end (exclusive) line indices of the old lines.
func findHunkLocation(lines []string, hunk Hunk) (startLine, endLine int, err error) {
	// If we have no context and no old lines, this is an append operation
	if hunk.ContextBefore == "" && hunk.ContextAfter == "" && len(hunk.OldLines) == 0 {
		end := len(lines)
		if lines[end-1] == "" {
			end-- // what follows the last line end is no line
		}
		return end, end, nil
	}

	const maxDistance = 3 // max Levenshtein distance for a context line

	type candidate struct {
		start int
		end   int
		score int // lower is better (sum of distances)
	}
	var candidates []candidate

	for i := 0; i <= len(lines)-len(hunk.OldLines); i++ {
		score := 0

		// Check context before
		if hunk.ContextBefore != "" {
			if i == 0 {
				// No preceding line to check context
				continue
			}
			dist := levenshteinDistance(
				strings.TrimSpace(lines[i-1]),
				strings.TrimSpace(hunk.ContextBefore),
			)
			if dist > maxDistance {
				continue
			}
			score += dist
		}

		// Check old lines match
		if len(hunk.OldLines) > 0 {
			if i+len(hunk.OldLines) > len(lines) {
				continue
			}
			oldMatch := true
			for j, oldLine := range hunk.OldLines {
				// Only the white space may differ. A line with other text is not
				// the one to replace: someone may have changed it since.
				if strings.Join(strings.Fields(lines[i+j]), " ") != strings.Join(strings.Fields(oldLine), " ") {
					oldMatch = false
					break
				}
				if strings.TrimSpace(lines[i+j]) != strings.TrimSpace(oldLine) {
					score++
				}
			}
			if !oldMatch {
				continue
			}
		}

		end := i + len(hunk.OldLines)

		// Check context after
		if hunk.ContextAfter != "" {
			if end >= len(lines) {
				continue
			}
			dist := levenshteinDistance(
				strings.TrimSpace(lines[end]),
				strings.TrimSpace(hunk.ContextAfter),
			)
			if dist > maxDistance {
				continue
			}
			score += dist
		}

		candidates = append(candidates, candidate{start: i, end: end, score: score})
	}

	if len(candidates) == 0 {
		return 0, 0, fmt.Errorf("could not find location for hunk (context_before=%q, old_lines=%d)", hunk.ContextBefore, len(hunk.OldLines))
	}

	// Find best match
	best := candidates[0]
	ambiguous := false
	for _, c := range candidates[1:] {
		if c.score < best.score {
			best = c
			ambiguous = false
		} else if c.score == best.score {
			ambiguous = true
		}
	}

	if ambiguous {
		return 0, 0, fmt.Errorf("ambiguous context match: multiple locations match equally well (context_before=%q)", hunk.ContextBefore)
	}

	return best.start, best.end, nil
}

// levenshteinDistance calculates the Levenshtein edit distance between two strings.
func levenshteinDistance(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	if string(ra) == string(rb) {
		return 0
	}
	la := len(ra)
	lb := len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}

	// Use two rows for space efficiency
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)

	for j := 0; j <= lb; j++ {
		prev[j] = j
	}

	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			ins := curr[j-1] + 1
			del := prev[j] + 1
			sub := prev[j-1] + cost
			min := ins
			if del < min {
				min = del
			}
			if sub < min {
				min = sub
			}
			curr[j] = min
		}
		prev, curr = curr, prev
	}

	return prev[lb]
}

// PatchTool implements the Tool interface for applying structured patches.
type PatchTool struct{}

// PatchInput is the typed input for PatchTool.
type PatchInput struct {
	Patch string `json:"patch"`
}

func (PatchTool) Name() string { return "Patch" }

func (PatchTool) Description() string {
	return `Change several places or files with one patch. Either all of it is applied or nothing.

*** Begin Patch
*** Update File: path/to/file.go
@@@ line before the change @@@
- old line
+ new line
@@@ line after the change @@@
*** Create File: path/to/new.go
+ first line
*** Delete File: path/to/old.go
*** End Patch

Each removed line starts with "- " and each added line with "+ ", followed by the line with its indentation.`
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (PatchTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"patch": {Type: "string", Description: "Patch content in the *** Begin Patch format"},
		},
		Required: []string{"patch"},
	}
}

func (PatchTool) Parameters() map[string]interface{} {
	return patchSchema.ToJSONSchema()
}

// patchSchema is the single source of truth for Patch's input schema.
var patchSchema = PatchTool{}.Schema()

func (PatchTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	params, err := DecodeInput[PatchInput]("Patch", input)
	if err != nil {
		return "", err
	}
	if params.Patch == "" {
		return "", fmt.Errorf("patch content is required")
	}

	parser, err := ParsePatch(params.Patch)
	if err != nil {
		return "", fmt.Errorf("failed to parse patch: %w", err)
	}

	modified, err := parser.ApplyAll(ctx)
	if err != nil {
		return "", err
	}

	out := fmt.Sprintf("Successfully applied patch to %d file(s): %s", len(modified), strings.Join(modified, ", "))
	// Only files whose post-write probe reads as text are formatted or
	// trigger hierarchy delivery (binary results and deleted paths,
	// which no longer probe as text, never do), and every error return
	// above leaves claims unconsumed.
	var accessed []string
	for _, p := range modified {
		if !pathLooksBinary(p) {
			accessed = append(accessed, p)
		}
	}
	if len(accessed) == 0 {
		return out, nil
	}
	// LSP format-on-edit (env-gated off by default; warning-only on
	// failure) over the same text-file set, aggregated into one suffix
	// before the hierarchy append — mirroring Write's ordering, so the
	// hunkreview after-snapshot stays stale by the formatting delta
	// only.
	for _, p := range accessed {
		out += postWriteLSPFormat(ctx, p)
	}
	// Hierarchy trigger: the confirmation above is plain text (no code
	// parses it back), so appending after it is safe — same seam as
	// StructuredEdit, aggregated over every file this patch wrote.
	return appendHierarchyInstructionsForPaths(ctx, accessed, out), nil
}
