package spec

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ConvergenceGap classifies a gap between spec and implementation.
type ConvergenceGap struct {
	Description string `json:"description"`
	Category    string `json:"category"` // missing, partial, contradicts, unrequested
	Severity    string `json:"severity"` // critical, high, medium, low
	Source      string `json:"source"`   // which spec requirement or section
}

// ConvergenceReport is the output of a convergence assessment.
type ConvergenceReport struct {
	Converged bool             `json:"converged"`
	Gaps      []ConvergenceGap `json:"gaps,omitempty"`
	Summary   string           `json:"summary"`
}

// RestartOptions controls how ArchiveAndRestart archives a diverged spec
// attempt and seeds the fresh replacement spec directory with learnings.
type RestartOptions struct {
	Reason      string
	WhatWorked  string
	Constraints string
	KeepMockups bool
}

// RestartResult reports where the previous attempt was archived and where the
// fresh replacement spec was initialized.
type RestartResult struct {
	OldSlug        string `json:"old_slug"`
	NewSlug        string `json:"new_slug"`
	ArchiveDir     string `json:"archive_dir,omitempty"`
	NewSpecDir     string `json:"new_spec_dir"`
	LearningsPath  string `json:"learnings_path"`
	AttemptNumber  int    `json:"attempt_number"`
	MockupsCarried bool   `json:"mockups_carried"`
}

var (
	reRestartSlug    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	reVersionSuffix  = regexp.MustCompile(`-v(\d+)$`)
	reArchiveAttempt = regexp.MustCompile(`-attempt-(\d+)-`)
)

// ArchiveAndRestart archives `.reflect/specs/<slug>` into
// `.reflect/specs/.archive/<slug>-attempt-<N>-<ts>/` and initializes a fresh
// spec directory pre-seeded with `learnings.md` (plus carried-over `mockups/`
// when opts.KeepMockups is true). It never modifies git state or workspace code.
func ArchiveAndRestart(cwd, slug string, opts RestartOptions) (RestartResult, error) {
	if strings.TrimSpace(cwd) == "" {
		return RestartResult{}, errors.New("working directory is required")
	}
	slug = strings.TrimSpace(slug)
	if !reRestartSlug.MatchString(slug) {
		return RestartResult{}, fmt.Errorf("invalid spec slug %q", slug)
	}
	reason := strings.TrimSpace(opts.Reason)
	if reason == "" {
		reason = "Previous attempt diverged; restarting with updated understanding."
	}

	specsRoot := filepath.Join(cwd, ".reflect", "specs")
	oldDir := filepath.Join(specsRoot, slug)
	archiveRoot := filepath.Join(specsRoot, ".archive")

	baseSlug := reVersionSuffix.ReplaceAllString(slug, "")
	if baseSlug == "" {
		baseSlug = slug
	}

	attemptNum := nextAttemptNumber(archiveRoot, baseSlug)
	newSlug := fmt.Sprintf("%s-v%d", baseSlug, attemptNum+1)
	if len(newSlug) > 64 {
		trim := 64 - len(fmt.Sprintf("-v%d", attemptNum+1))
		if trim < 1 {
			trim = 1
		}
		newSlug = fmt.Sprintf("%s-v%d", strings.TrimRight(baseSlug[:trim], "-"), attemptNum+1)
	}

	var priorLearnings string
	var archiveDir string
	if info, err := os.Stat(oldDir); err == nil && info.IsDir() {
		if prev, readErr := os.ReadFile(filepath.Join(oldDir, "learnings.md")); readErr == nil { // #nosec G304 -- validated slug under specsRoot
			priorLearnings = strings.TrimSpace(string(prev))
		}
		if err := os.MkdirAll(archiveRoot, 0o700); err != nil {
			return RestartResult{}, fmt.Errorf("create spec archive directory: %w", err)
		}
		archiveDir = filepath.Join(archiveRoot, fmt.Sprintf("%s-attempt-%d-%d", baseSlug, attemptNum, time.Now().UTC().Unix()))
		if err := os.Rename(oldDir, archiveDir); err != nil {
			return RestartResult{}, fmt.Errorf("archive spec %q: %w", slug, err)
		}
	}

	newDir := filepath.Join(specsRoot, newSlug)
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		return RestartResult{}, fmt.Errorf("create restarted spec directory: %w", err)
	}

	mockupsCarried := false
	if opts.KeepMockups && archiveDir != "" {
		srcMockups := filepath.Join(archiveDir, "mockups")
		if info, err := os.Stat(srcMockups); err == nil && info.IsDir() {
			if err := copyDirNonHidden(srcMockups, filepath.Join(newDir, "mockups")); err == nil {
				mockupsCarried = true
			}
		}
	}

	learningsPath := filepath.Join(newDir, "learnings.md")
	content := formatLearningsMarkdown(slug, attemptNum, archiveDir, opts, reason, priorLearnings)
	if err := os.WriteFile(learningsPath, []byte(content), 0o600); err != nil {
		return RestartResult{}, fmt.Errorf("write learnings.md: %w", err)
	}

	return RestartResult{
		OldSlug:        slug,
		NewSlug:        newSlug,
		ArchiveDir:     archiveDir,
		NewSpecDir:     newDir,
		LearningsPath:  learningsPath,
		AttemptNumber:  attemptNum,
		MockupsCarried: mockupsCarried,
	}, nil
}

func nextAttemptNumber(archiveRoot, baseSlug string) int {
	entries, err := os.ReadDir(archiveRoot)
	if err != nil {
		return 1
	}
	prefix := baseSlug + "-attempt-"
	maxNum := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if m := reArchiveAttempt.FindStringSubmatch(name); len(m) == 2 {
			var n int
			_, _ = fmt.Sscanf(m[1], "%d", &n)
			if n > maxNum {
				maxNum = n
			}
		}
	}
	return maxNum + 1
}

func formatLearningsMarkdown(oldSlug string, attemptNum int, archiveDir string, opts RestartOptions, reason, priorLearnings string) string {
	var b strings.Builder
	b.WriteString("# Restart Learnings\n\n")
	fmt.Fprintf(&b, "- **Restarted at:** %s\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- **Previous spec:** `%s` (attempt #%d)\n", oldSlug, attemptNum)
	if archiveDir != "" {
		fmt.Fprintf(&b, "- **Archived artifacts:** `%s`\n", archiveDir)
	}
	b.WriteString("\n## Why We Restarted (Divergence)\n\n")
	b.WriteString(reason + "\n")

	if worked := strings.TrimSpace(opts.WhatWorked); worked != "" {
		b.WriteString("\n## What Worked & Should Be Kept\n\n")
		b.WriteString(worked + "\n")
	}
	if constraints := strings.TrimSpace(opts.Constraints); constraints != "" {
		b.WriteString("\n## New Constraints & Insights\n\n")
		b.WriteString(constraints + "\n")
	}
	if priorLearnings != "" {
		b.WriteString("\n## Earlier Restart History\n\n")
		b.WriteString(priorLearnings + "\n")
	}
	return b.String()
}

func copyDirNonHidden(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == src {
			return os.MkdirAll(dst, 0o700)
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		in, err := os.Open(p) // #nosec G304 -- walked inside validated archiveDir/mockups
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- target under validated newDir/mockups
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}
