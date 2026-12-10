package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type GlobTool struct{}

func (GlobTool) Name() string        { return "Glob" }
func (GlobTool) RiskLevel() string   { return "low" }
func (GlobTool) Aliases() []string   { return []string{"glob"} }
func (GlobTool) Description() string { return "Find files matching a glob pattern." }

type GlobInput struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
}

func (GlobTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"pattern": {Type: "string", Description: "Glob pattern (e.g. **/*.go)"},
			"path":    {Type: "string", Description: "Root directory (default: current dir)"},
		},
		Required: []string{"pattern"},
	}
}

func (GlobTool) Parameters() map[string]interface{} {
	return globSchema.ToJSONSchema()
}

var globSchema = GlobTool{}.Schema()

func (GlobTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[GlobInput]("Glob", input)
	if err != nil {
		return "", err
	}
	root := p.Path
	if root == "" {
		root = "."
	}
	root = resolveToolPath(ctx, root)
	if err := validatePathAllowed(ctx, root); err != nil {
		return "", err
	}
	rootAbs, _ := guardedAbs(root)
	if rootAbs == "" {
		rootAbs = root
	}

	var matches []string
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "dist" {
				return filepath.SkipDir
			}
			if d.Type()&os.ModeSymlink != 0 {
				return filepath.SkipDir
			}
			return nil
		}
		if resolved, rerr := guardedAbs(path); rerr == nil {
			if !sameOrWithin(resolved, rootAbs) {
				return nil
			}
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		matched := matchGlobPattern(p.Pattern, rel) || matchGlobPattern(p.Pattern, filepath.Base(path))
		if matched {
			matches = append(matches, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "No files found (" + ACISuccessNoOutput + ")", nil
	}
	out := fmt.Sprintf("%d files:\n%s", len(matches), strings.Join(matches, "\n"))
	// Hierarchy trigger: matched paths count as accessed, except paths
	// whose bounded probe reads as binary (Glob lists names only, so the
	// probe exists solely to keep binary matches from triggering, mirroring
	// Read/Grep). The listing itself is unchanged and still includes
	// binary matches. Probing is bounded: at most
	// maxHierarchyTriggerPaths probes per call, so a large binary-heavy
	// listing cannot turn into unbounded file opens.
	var accessed []string
	probed := 0
	for _, match := range matches {
		if probed >= maxHierarchyTriggerPaths {
			break
		}
		probed++
		if pathLooksBinary(match) {
			continue
		}
		accessed = append(accessed, match)
	}
	return appendHierarchyInstructionsForPaths(ctx, accessed, out), nil
}

func matchGlobPattern(pattern, name string) bool {
	pattern = filepath.ToSlash(strings.TrimSpace(pattern))
	name = filepath.ToSlash(strings.TrimSpace(name))
	if pattern == "" {
		return name == ""
	}
	pSegs := strings.Split(pattern, "/")
	nSegs := strings.Split(name, "/")
	return matchGlobSegments(pSegs, nSegs)
}

func matchGlobSegments(p, n []string) bool {
	if len(p) == 0 {
		return len(n) == 0
	}
	if p[0] == "**" {
		for i := 0; i <= len(n); i++ {
			if matchGlobSegments(p[1:], n[i:]) {
				return true
			}
		}
		return false
	}
	if len(n) == 0 {
		return false
	}
	ok, err := filepath.Match(p[0], n[0])
	if err != nil || !ok {
		return false
	}
	return matchGlobSegments(p[1:], n[1:])
}
