package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SpecDirInRepo validates slug and resolves <repoRoot>/.reflect/specs/<slug>.
func SpecDirInRepo(repoRoot, slug string) (string, error) {
	if strings.TrimSpace(repoRoot) == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("getwd: %w", err)
		}
		repoRoot = cwd
	}
	return specDir(filepath.Join(repoRoot, ".reflect", "specs"), slug)
}

// LatestSpecWithTasks returns the most recently updated spec slug under
// <repoRoot>/.reflect/specs that has a tasks.md file. Specs with remaining
// unchecked tasks are preferred over already-completed specs.
func LatestSpecWithTasks(repoRoot string) (string, error) {
	if strings.TrimSpace(repoRoot) == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("getwd: %w", err)
		}
		repoRoot = cwd
	}
	specsRoot := filepath.Join(repoRoot, ".reflect", "specs")
	entries, err := os.ReadDir(specsRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("read specs dir: %w", err)
	}

	type candidate struct {
		slug      string
		unchecked bool
		updatedAt time.Time
	}
	var cands []candidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		slug := entry.Name()
		dir, err := specDir(specsRoot, slug)
		if err != nil {
			continue
		}
		tasksData, err := os.ReadFile(filepath.Join(dir, "tasks.md")) // #nosec G304 -- validated slug under .reflect/specs
		if err != nil {
			continue
		}
		tasks := ParseTasks(string(tasksData))
		hasUnchecked := false
		for _, t := range tasks {
			if !t.Completed {
				hasUnchecked = true
				break
			}
		}
		var updatedAt time.Time
		if metaData, err := os.ReadFile(filepath.Join(dir, "spec.json")); err == nil { // #nosec G304 -- validated slug under .reflect/specs
			var meta StageMeta
			if json.Unmarshal(metaData, &meta) == nil {
				updatedAt = meta.UpdatedAt
			}
		}
		if updatedAt.IsZero() {
			if info, err := entry.Info(); err == nil {
				updatedAt = info.ModTime()
			}
		}
		cands = append(cands, candidate{
			slug:      slug,
			unchecked: hasUnchecked,
			updatedAt: updatedAt,
		})
	}
	if len(cands) == 0 {
		return "", nil
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].unchecked != cands[j].unchecked {
			return cands[i].unchecked
		}
		if !cands[i].updatedAt.Equal(cands[j].updatedAt) {
			return cands[i].updatedAt.After(cands[j].updatedAt)
		}
		return cands[i].slug < cands[j].slug
	})
	return cands[0].slug, nil
}

// MarkTaskCompleted checks off a single `- [ ]` checkbox in tasks.md as `- [x]`.
// It prefers target.LineNumber (1-based) and falls back to matching target.Description.
func MarkTaskCompleted(tasksPath string, target Task) error {
	cleanPath := filepath.Clean(tasksPath)
	raw, err := os.ReadFile(cleanPath) // #nosec G304 -- caller passes validated spec tasks.md path
	if err != nil {
		return fmt.Errorf("read tasks.md: %w", err)
	}
	content := string(raw)
	lines := strings.Split(content, "\n")

	replaceLine := func(idx int) bool {
		if idx < 0 || idx >= len(lines) {
			return false
		}
		trimmed := strings.TrimSpace(lines[idx])
		if !strings.HasPrefix(trimmed, "- [ ]") {
			return false
		}
		lines[idx] = strings.Replace(lines[idx], "- [ ]", "- [x]", 1)
		return true
	}

	marked := false
	if target.LineNumber > 0 {
		idx := target.LineNumber - 1
		if idx >= 0 && idx < len(lines) {
			lineDesc := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[idx]), "- [ ]"))
			if target.Description == "" || strings.Contains(lineDesc, target.Description) || lineDesc == target.Description {
				marked = replaceLine(idx)
			}
		}
	}
	if !marked && strings.TrimSpace(target.Description) != "" {
		for idx := range lines {
			trimmed := strings.TrimSpace(lines[idx])
			if strings.HasPrefix(trimmed, "- [ ]") && strings.Contains(trimmed, target.Description) {
				marked = replaceLine(idx)
				break
			}
		}
	}
	if !marked {
		return fmt.Errorf("unchecked task line not found for %q (line %d)", target.Description, target.LineNumber)
	}

	updated := strings.Join(lines, "\n")
	if err := os.WriteFile(cleanPath, []byte(updated), 0o600); err != nil {
		return fmt.Errorf("write tasks.md: %w", err)
	}
	return nil
}
