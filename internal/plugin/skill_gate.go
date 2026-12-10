package plugin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Auto-skill write gate (P1-7/G23).
//
// Every machine-authored skill write (CLI `skills create` and the
// session distiller) must pass, in order:
//  1. Lint: frontmatter/metadata validation (ValidateSkillFile rules)
//     plus the Unicode audit scan, and a hard size cap. CRITICAL
//     findings block activation.
//  2. Approval: an explicit SkillApprovalFunc decision. This is the
//     seam callers back with interactive confirmation (CLI stdin
//     prompt) or an engine approval gate; a nil approver with
//     RequireApproval fails closed.
//
// A blocked skill is written to the quarantine draft area
// (<state>/skills/.quarantine/<name>/SKILL.md) — never to the active
// skills dir — and the caller gets ErrSkillQuarantined /
// ErrSkillApprovalDenied with the draft path. Quarantined drafts are
// inert: neither LoadSmartSkills nor the filesystem skill provider
// treats .quarantine/<name> as an active skill.

const MaxAutoSkillBytes = 500 * 1024

var (
	ErrSkillQuarantined     = errors.New("auto-skill quarantined by linter")
	ErrSkillApprovalDenied  = errors.New("auto-skill approval denied")
	ErrSkillApprovalMissing = errors.New("auto-skill approval required but no approver configured")
)

// SkillApprovalRequest is presented to the approver before a
// lint-clean machine-authored skill becomes active.
type SkillApprovalRequest struct {
	Name       string
	Content    string
	Source     string // e.g. "skills create", "distiller"
	Validation []SkillValidationFinding
	Audit      []AuditFinding
}

// SkillApprovalFunc decides whether a lint-clean skill may activate.
// Returning (false, nil) denies; an error aborts (fail closed).
type SkillApprovalFunc func(req SkillApprovalRequest) (bool, error)

// SkillGateOptions controls SaveNewSkillGated.
type SkillGateOptions struct {
	Approve         SkillApprovalFunc
	RequireApproval bool
	Source          string
}

// SkillGateResult reports where a gated write landed.
type SkillGateResult struct {
	Path        string
	Quarantined bool
	Validation  []SkillValidationFinding
	Audit       []AuditFinding
}

// LintSkillContent runs the auto-skill linter over in-memory content:
// structural validation (reusing ValidateSkillFile rules), the Unicode
// audit scan, and the hard size cap. The returned validation findings
// include a CRITICAL entry when content exceeds MaxAutoSkillBytes.
func LintSkillContent(name, content string) ([]SkillValidationFinding, []AuditFinding) {
	skill := parseSmartSkill(content)
	if skill.Name == "" {
		skill.Name = name
	}
	validation := validateParsedSkill(skill, "SKILL.md", name)
	if len(content) > MaxAutoSkillBytes {
		validation = append(validation, SkillValidationFinding{
			Path:     "SKILL.md",
			Severity: SeverityCritical,
			Message:  fmt.Sprintf("SKILL.md exceeds %d KiB auto-skill size cap", MaxAutoSkillBytes/1024),
		})
	}
	return validation, auditContent("SKILL.md", content)
}

func gateBlocking(validation []SkillValidationFinding, audit []AuditFinding) []string {
	var reasons []string
	for _, f := range validation {
		if f.Severity == SeverityCritical {
			reasons = append(reasons, f.Message)
		}
	}
	for _, f := range audit {
		if f.Severity == SeverityCritical {
			reasons = append(reasons, f.Message)
		}
	}
	return reasons
}

var nonSlugRun = regexp.MustCompile(`[^a-z0-9]+`)

// SanitizeSkillName converts a free-form skill name to lowercase
// kebab-case suitable for a skill directory. It returns "" when
// nothing slug-like remains.
func SanitizeSkillName(name string) string {
	lowered := strings.ToLower(strings.TrimSpace(name))
	slug := nonSlugRun.ReplaceAllString(lowered, "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 64 {
		slug = strings.TrimRight(slug[:64], "-")
	}
	return slug
}

// SaveNewSkillGated lints, seeks approval, and only then persists an
// active skill. Blocked writes land in quarantine and return a
// non-nil error wrapping ErrSkillQuarantined or
// ErrSkillApprovalDenied together with the draft path in the result.
func SaveNewSkillGated(name, content string, opts SkillGateOptions) (SkillGateResult, error) {
	result := SkillGateResult{}
	if name == "" {
		return result, fmt.Errorf("skill name is required")
	}
	validation, audit := LintSkillContent(name, content)
	result.Validation = validation
	result.Audit = audit

	quarantine := func(err error) (SkillGateResult, error) {
		path, qerr := QuarantineSkill(name, content)
		if qerr != nil {
			return result, fmt.Errorf("%w (and quarantine write failed: %w)", err, qerr)
		}
		result.Path = path
		result.Quarantined = true
		return result, err
	}

	if reasons := gateBlocking(validation, audit); len(reasons) > 0 {
		return quarantine(fmt.Errorf("%w: %s", ErrSkillQuarantined, strings.Join(reasons, "; ")))
	}

	if opts.RequireApproval {
		if opts.Approve == nil {
			return quarantine(fmt.Errorf("%w: refusing to activate [%s] skill %q without an approver", ErrSkillApprovalMissing, opts.Source, name))
		}
		approved, err := opts.Approve(SkillApprovalRequest{
			Name:       name,
			Content:    content,
			Source:     opts.Source,
			Validation: validation,
			Audit:      audit,
		})
		if err != nil {
			return quarantine(fmt.Errorf("%w: approver error for skill %q: %w", ErrSkillApprovalDenied, name, err))
		}
		if !approved {
			return quarantine(fmt.Errorf("%w: skill %q [%s] was not approved for activation", ErrSkillApprovalDenied, name, opts.Source))
		}
	}

	path, err := SaveNewSkill(name, content)
	if err != nil {
		return result, err
	}
	result.Path = path
	return result, nil
}

// QuarantineSkill writes content to the inert draft area and returns
// its path. Collisions get a -2, -3, ... suffix so an existing draft
// is never overwritten silently.
func QuarantineSkill(name, content string) (string, error) {
	base := SanitizeSkillName(name)
	if base == "" {
		base = "unnamed-skill"
	}
	root := filepath.Join(storage.StateDir(), "skills", ".quarantine")
	for i := 1; ; i++ {
		dirName := base
		if i > 1 {
			dirName = fmt.Sprintf("%s-%d", base, i)
		}
		dir := filepath.Join(root, dirName)
		path := filepath.Join(dir, "SKILL.md")
		if _, err := os.Stat(path); err == nil {
			continue
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return "", fmt.Errorf("create quarantine dir: %w", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return "", fmt.Errorf("write quarantined skill: %w", err)
		}
		return path, nil
	}
}

// QuarantineDir returns the draft area root.
func QuarantineDir() string {
	return filepath.Join(storage.StateDir(), "skills", ".quarantine")
}

// findQuarantinedDraft returns the sanitized base name and the path
// of the oldest quarantined draft for name (<name>, <name>-2, ...).
func findQuarantinedDraft(name string) (string, string, error) {
	base := SanitizeSkillName(name)
	if base == "" {
		return "", "", fmt.Errorf("invalid skill name %q", name)
	}
	for i := 1; i <= 100; i++ {
		dirName := base
		if i > 1 {
			dirName = fmt.Sprintf("%s-%d", base, i)
		}
		candidate := filepath.Join(QuarantineDir(), dirName, "SKILL.md")
		if _, err := os.Stat(candidate); err == nil {
			return base, candidate, nil
		}
	}
	return "", "", fmt.Errorf("no quarantined draft for skill %q", name)
}

// ReadQuarantinedSkill returns the content and SKILL.md path of the
// oldest quarantined draft for name.
func ReadQuarantinedSkill(name string) (string, string, error) {
	_, draftPath, err := findQuarantinedDraft(name)
	if err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(draftPath) // #nosec G304 -- path built from sanitized name under quarantine dir
	if err != nil {
		return "", "", err
	}
	return string(data), draftPath, nil
}

// QuarantinedSkill describes one inert draft in the quarantine area.
type QuarantinedSkill struct {
	// Name is the draft directory name (e.g. "tidy-skill" or
	// "tidy-skill-2" for a collision-suffixed draft).
	Name string `json:"name"`
	// Path is the draft's SKILL.md path.
	Path string `json:"path"`
	// StagedAt is the draft SKILL.md modification time: no other
	// timestamp is recorded for a quarantined draft.
	StagedAt time.Time `json:"staged_at"`
	// Reason lists the findings that block the gate if they are
	// still present. It is empty for a lint-clean draft; the
	// original quarantine reason (lint, denial, missing approver)
	// is not recorded on disk.
	Reason string `json:"reason,omitempty"`
}

// ListQuarantinedSkills returns every quarantined draft, sorted by
// directory name. A missing quarantine dir is an empty list, not an
// error.
func ListQuarantinedSkills() ([]QuarantinedSkill, error) {
	root := QuarantineDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read quarantine dir: %w", err)
	}
	var drafts []QuarantinedSkill
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name(), "SKILL.md")
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		draft := QuarantinedSkill{
			Name:     entry.Name(),
			Path:     path,
			StagedAt: info.ModTime(),
		}
		if info.Size() > MaxAutoSkillBytes {
			draft.Reason = fmt.Sprintf("SKILL.md exceeds %d KiB auto-skill size cap", MaxAutoSkillBytes/1024)
		} else if data, err := os.ReadFile(path); err != nil { // #nosec G304 -- path enumerated under the quarantine dir
			draft.Reason = fmt.Sprintf("unreadable draft: %v", err)
		} else {
			validation, audit := LintSkillContent(entry.Name(), string(data))
			draft.Reason = strings.Join(gateBlocking(validation, audit), "; ")
		}
		drafts = append(drafts, draft)
	}
	sort.Slice(drafts, func(i, j int) bool { return drafts[i].Name < drafts[j].Name })
	return drafts, nil
}

// RemoveQuarantinedSkill deletes the oldest quarantined draft for
// name (its whole draft directory). The name is slug-sanitized
// first, so the removal can never escape the quarantine dir.
func RemoveQuarantinedSkill(name string) error {
	_, draftPath, err := findQuarantinedDraft(name)
	if err != nil {
		return err
	}
	dir := filepath.Dir(draftPath)
	root := QuarantineDir()
	if dir == root || !strings.HasPrefix(dir, root+string(filepath.Separator)) {
		return fmt.Errorf("refusing to remove quarantined draft outside %s", root)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove quarantined skill %q: %w", name, err)
	}
	return nil
}

// PromoteQuarantinedSkillGated promotes a quarantined draft with
// the same gate ordering as SaveNewSkillGated: re-lint first
// (blocking findings refuse before any approval prompt), then
// approval when RequireApproval is set (a nil approver fails
// closed; denial or approver error leaves the draft quarantined),
// then activation via PromoteQuarantinedSkill, which re-lints
// again. Unlike SaveNewSkillGated a blocked promote writes no
// second quarantine copy: the draft is already quarantined. The
// result path is the draft path when blocked and the active path
// on success.
func PromoteQuarantinedSkillGated(name string, opts SkillGateOptions) (SkillGateResult, error) {
	result := SkillGateResult{}
	base, draftPath, err := findQuarantinedDraft(name)
	if err != nil {
		return result, err
	}
	data, err := os.ReadFile(draftPath) // #nosec G304 -- path built from sanitized name under quarantine dir
	if err != nil {
		return result, err
	}
	content := string(data)
	validation, audit := LintSkillContent(base, content)
	result.Validation = validation
	result.Audit = audit
	result.Path = draftPath
	result.Quarantined = true

	if reasons := gateBlocking(validation, audit); len(reasons) > 0 {
		return result, fmt.Errorf("%w: %s", ErrSkillQuarantined, strings.Join(reasons, "; "))
	}
	if opts.RequireApproval {
		source := opts.Source
		if source == "" {
			source = "skills quarantine promote"
		}
		if opts.Approve == nil {
			return result, fmt.Errorf("%w: refusing to activate [%s] skill %q without an approver", ErrSkillApprovalMissing, source, name)
		}
		approved, err := opts.Approve(SkillApprovalRequest{
			Name:       name,
			Content:    content,
			Source:     source,
			Validation: validation,
			Audit:      audit,
		})
		if err != nil {
			return result, fmt.Errorf("%w: approver error for skill %q: %w", ErrSkillApprovalDenied, name, err)
		}
		if !approved {
			return result, fmt.Errorf("%w: skill %q [%s] was not approved for activation", ErrSkillApprovalDenied, name, source)
		}
	}
	activePath, promoted, err := PromoteQuarantinedSkill(name)
	if err != nil {
		return result, err
	}
	if !promoted {
		return result, fmt.Errorf("quarantined skill %q was not promoted", name)
	}
	result.Path = activePath
	result.Quarantined = false
	return result, nil
}

// PromoteQuarantinedSkill re-lints the oldest quarantined draft for
// name and, when clean and not already active, moves it to the active
// skills dir. It returns (activePath, promoted, error); a lint failure
// leaves the draft in place.
func PromoteQuarantinedSkill(name string) (string, bool, error) {
	base, draftPath, err := findQuarantinedDraft(name)
	if err != nil {
		return "", false, err
	}
	data, err := os.ReadFile(draftPath) // #nosec G304 -- path built from sanitized name under quarantine dir
	if err != nil {
		return "", false, err
	}
	validation, audit := LintSkillContent(base, string(data))
	if reasons := gateBlocking(validation, audit); len(reasons) > 0 {
		return "", false, fmt.Errorf("%w: %s", ErrSkillQuarantined, strings.Join(reasons, "; "))
	}
	activePath, err := SaveNewSkill(base, string(data))
	if err != nil {
		return "", false, err
	}
	_ = os.Remove(draftPath)
	// Best effort: drop the emptied draft dir (fails harmlessly if
	// the dir holds anything else).
	_ = os.Remove(filepath.Dir(draftPath))
	return activePath, true, nil
}
