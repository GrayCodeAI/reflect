package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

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
// (<state>/skills/.quarantine/<name>/SKILL.md, plus a meta.json
// sidecar recording the reason kind, bounded/redacted error, source,
// and timestamp) — never to the active skills dir — and the caller gets
// ErrSkillQuarantined / ErrSkillApprovalDenied with the draft path.
// Quarantined drafts are inert: neither LoadSmartSkills nor the
// filesystem skill provider treats .quarantine/<name> as an active skill.

const MaxAutoSkillBytes = 500 * 1024

var (
	ErrSkillQuarantined     = errors.New("auto-skill quarantined by linter")
	ErrSkillApprovalDenied  = errors.New("auto-skill approval denied")
	ErrSkillApprovalMissing = errors.New("auto-skill approval required but no approver configured")
)

// QuarantineReasonKind classifies why a draft was quarantined. It is
// recorded in the draft's meta.json sidecar (see QuarantineMeta) so the
// original reason survives later lint-rule changes.
type QuarantineReasonKind string

const (
	QuarantineReasonLint            QuarantineReasonKind = "lint"
	QuarantineReasonOversize        QuarantineReasonKind = "oversize"
	QuarantineReasonApprovalDenied  QuarantineReasonKind = "approval-denied"
	QuarantineReasonMissingApprover QuarantineReasonKind = "missing-approver"
)

// quarantineMetaFile is the sidecar written beside a quarantined draft's
// SKILL.md.
const quarantineMetaFile = "meta.json"

// quarantineMetaMaxBytes bounds a sidecar accepted on read; anything
// larger is treated as corrupt and falls back to lint recomputation.
const quarantineMetaMaxBytes = 64 * 1024

// quarantineReasonMaxRunes bounds the recorded error/source strings.
const quarantineReasonMaxRunes = 512

// QuarantineMeta is the on-disk sidecar (meta.json) recording why a
// draft was quarantined. Error and Source are bounded and redacted on
// write (see boundQuarantineText); skill content is never recorded here.
type QuarantineMeta struct {
	// Reason is the quarantine kind: lint, oversize, approval-denied,
	// or missing-approver. Empty only for a direct QuarantineSkill call
	// on lint-clean content, where no gate reason is known.
	Reason QuarantineReasonKind `json:"reason"`
	// Error is the recorded error string that caused the quarantine.
	Error string `json:"error,omitempty"`
	// Source is the gate caller's source (e.g. "skills create").
	Source string `json:"source,omitempty"`
	// StagedAt is when the draft was quarantined (UTC).
	StagedAt time.Time `json:"staged_at"`
}

var (
	quarantineCredentialAssignment = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|password|passwd|secret|authorization)\b(\s*[:=]\s*)(?:Bearer\s+)?[^\s"']+`)
	quarantineBearerToken          = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	quarantineAPIKey               = regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)
)

// boundQuarantineText redacts obvious credential values from s, strips
// control characters, and truncates to quarantineReasonMaxRunes runes.
// It is applied to the sidecar's error and source fields on both write
// and read so a hand-edited meta.json cannot smuggle unbounded or
// secret-bearing text into list output.
func boundQuarantineText(s string) string {
	s = quarantineCredentialAssignment.ReplaceAllString(s, "${1}${2}[REDACTED]")
	s = quarantineBearerToken.ReplaceAllString(s, "Bearer [REDACTED]")
	s = quarantineAPIKey.ReplaceAllString(s, "[REDACTED]")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if runes := []rune(s); len(runes) > quarantineReasonMaxRunes {
		return string(runes[:quarantineReasonMaxRunes-3]) + "..."
	}
	return s
}

// normalizeQuarantineMeta bounds/redacts a meta for writing: unknown
// kinds collapse to empty, and a zero timestamp becomes now (UTC).
func normalizeQuarantineMeta(meta QuarantineMeta) QuarantineMeta {
	switch meta.Reason {
	case QuarantineReasonLint, QuarantineReasonOversize,
		QuarantineReasonApprovalDenied, QuarantineReasonMissingApprover:
	default:
		meta.Reason = ""
	}
	meta.Error = boundQuarantineText(meta.Error)
	meta.Source = boundQuarantineText(meta.Source)
	if meta.StagedAt.IsZero() {
		meta.StagedAt = time.Now().UTC()
	} else {
		meta.StagedAt = meta.StagedAt.UTC()
	}
	return meta
}

// validQuarantineReasonKind reports whether kind is a recognised
// sidecar reason (empty is recognised: direct lint-clean quarantines).
func validQuarantineReasonKind(kind QuarantineReasonKind) bool {
	switch kind {
	case "", QuarantineReasonLint, QuarantineReasonOversize,
		QuarantineReasonApprovalDenied, QuarantineReasonMissingApprover:
		return true
	}
	return false
}

// readQuarantineMeta loads and validates the sidecar in dir. The second
// result is false for a missing, corrupt, oversized, empty, or
// unknown-kind sidecar; callers then fall back to recomputation. Error
// and source are re-bounded on read.
func readQuarantineMeta(dir string) (QuarantineMeta, bool) {
	path := filepath.Join(dir, quarantineMetaFile)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() > quarantineMetaMaxBytes {
		return QuarantineMeta{}, false
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path enumerated under the quarantine dir
	if err != nil {
		return QuarantineMeta{}, false
	}
	var meta QuarantineMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return QuarantineMeta{}, false
	}
	if !validQuarantineReasonKind(meta.Reason) {
		return QuarantineMeta{}, false
	}
	meta.Error = boundQuarantineText(meta.Error)
	meta.Source = boundQuarantineText(meta.Source)
	if meta.Reason == "" && meta.Error == "" && meta.Source == "" && meta.StagedAt.IsZero() {
		return QuarantineMeta{}, false
	}
	return meta, true
}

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

	quarantine := func(kind QuarantineReasonKind, err error) (SkillGateResult, error) {
		path, qerr := QuarantineSkillWithReason(name, content, QuarantineMeta{
			Reason:   kind,
			Error:    err.Error(),
			Source:   opts.Source,
			StagedAt: time.Now().UTC(),
		})
		if qerr != nil {
			return result, fmt.Errorf("%w (and quarantine write failed: %w)", err, qerr)
		}
		result.Path = path
		result.Quarantined = true
		return result, err
	}

	if reasons := gateBlocking(validation, audit); len(reasons) > 0 {
		kind := QuarantineReasonLint
		if len(content) > MaxAutoSkillBytes {
			kind = QuarantineReasonOversize
		}
		return quarantine(kind, fmt.Errorf("%w: %s", ErrSkillQuarantined, strings.Join(reasons, "; ")))
	}

	if opts.RequireApproval {
		if opts.Approve == nil {
			return quarantine(QuarantineReasonMissingApprover, fmt.Errorf("%w: refusing to activate [%s] skill %q without an approver", ErrSkillApprovalMissing, opts.Source, name))
		}
		approved, err := opts.Approve(SkillApprovalRequest{
			Name:       name,
			Content:    content,
			Source:     opts.Source,
			Validation: validation,
			Audit:      audit,
		})
		if err != nil {
			return quarantine(QuarantineReasonApprovalDenied, fmt.Errorf("%w: approver error for skill %q: %w", ErrSkillApprovalDenied, name, err))
		}
		if !approved {
			return quarantine(QuarantineReasonApprovalDenied, fmt.Errorf("%w: skill %q [%s] was not approved for activation", ErrSkillApprovalDenied, name, opts.Source))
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
// is never overwritten silently. The recorded reason is inferred from
// the content (oversize, otherwise the blocking lint findings, or empty
// when lint-clean — no gate decision is known on this path); callers
// that know the exact gate outcome should use QuarantineSkillWithReason.
func QuarantineSkill(name, content string) (string, error) {
	kind, reason := inferLintReason(name, content)
	return QuarantineSkillWithReason(name, content, QuarantineMeta{
		Reason:   kind,
		Error:    reason,
		StagedAt: time.Now().UTC(),
	})
}

// inferLintReason classifies content the way the gate's lint exit does
// and returns the blocking findings joined for display: oversize when
// over the size cap (with the size-cap wording ListQuarantinedSkills'
// recomputation uses), lint when any other finding blocks, and
// ("", "") when lint-clean.
func inferLintReason(name, content string) (QuarantineReasonKind, string) {
	if len(content) > MaxAutoSkillBytes {
		return QuarantineReasonOversize, fmt.Sprintf("SKILL.md exceeds %d KiB auto-skill size cap", MaxAutoSkillBytes/1024)
	}
	validation, audit := LintSkillContent(name, content)
	reasons := gateBlocking(validation, audit)
	if len(reasons) == 0 {
		return "", ""
	}
	return QuarantineReasonLint, strings.Join(reasons, "; ")
}

// QuarantineSkillWithReason writes content to the inert draft area
// together with a meta.json sidecar recording why it was quarantined,
// and returns the SKILL.md path. Meta fields are normalised first
// (bounded/redacted error and source, UTC timestamp; see
// normalizeQuarantineMeta). If the sidecar write fails, the draft file
// and directory are cleaned up best-effort and an error is returned, so
// a reported-successful quarantine always has its sidecar.
func QuarantineSkillWithReason(name, content string, meta QuarantineMeta) (string, error) {
	meta = normalizeQuarantineMeta(meta)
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
		data, err := json.MarshalIndent(meta, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, quarantineMetaFile), append(data, '\n'), 0o600)
		}
		if err != nil {
			_ = os.Remove(path)
			_ = os.Remove(filepath.Join(dir, quarantineMetaFile))
			_ = os.Remove(dir)
			return "", fmt.Errorf("write quarantine metadata: %w", err)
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
	// StagedAt is the draft SKILL.md modification time.
	StagedAt time.Time `json:"staged_at"`
	// Reason is the recorded quarantine error when a valid meta.json
	// sidecar exists; otherwise it is recomputed live from the draft
	// (the blocking lint findings still present). It is empty for a
	// lint-clean draft with no recorded error.
	Reason string `json:"reason,omitempty"`
	// ReasonKind is the recorded quarantine kind (lint, oversize,
	// approval-denied, missing-approver) from the sidecar, or inferred
	// from the live recomputation for legacy drafts without one. Empty
	// when neither records a kind (legacy lint-clean draft).
	ReasonKind QuarantineReasonKind `json:"reason_kind,omitempty"`
	// Source is the gate caller recorded in the sidecar, when any.
	Source string `json:"source,omitempty"`
	// QuarantinedAt is the sidecar's staged_at timestamp. Zero for
	// legacy drafts without a valid sidecar.
	QuarantinedAt time.Time `json:"quarantined_at,omitempty"`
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
		// Prefer the recorded sidecar reason: it names the original
		// quarantine cause even when the draft re-lints clean today
		// (approval outcomes) and survives lint-rule changes. Missing
		// or corrupt sidecars (legacy drafts) fall back to the live
		// recomputation below.
		if meta, ok := readQuarantineMeta(filepath.Dir(path)); ok {
			draft.Reason = meta.Error
			draft.ReasonKind = meta.Reason
			draft.Source = meta.Source
			draft.QuarantinedAt = meta.StagedAt
		} else if info.Size() > MaxAutoSkillBytes {
			draft.Reason = fmt.Sprintf("SKILL.md exceeds %d KiB auto-skill size cap", MaxAutoSkillBytes/1024)
			draft.ReasonKind = QuarantineReasonOversize
		} else if data, err := os.ReadFile(path); err != nil { // #nosec G304 -- path enumerated under the quarantine dir
			draft.Reason = fmt.Sprintf("unreadable draft: %v", err)
		} else {
			validation, audit := LintSkillContent(entry.Name(), string(data))
			draft.Reason = strings.Join(gateBlocking(validation, audit), "; ")
			if draft.Reason != "" {
				draft.ReasonKind = QuarantineReasonLint
			}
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
// leaves the draft in place. The recorded meta.json reason is display
// history only: promotion always re-lints the live draft content and
// never trusts the sidecar.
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
	// Best effort: drop the sidecar and the emptied draft dir (the dir
	// removal fails harmlessly if it holds anything else).
	_ = os.Remove(filepath.Join(filepath.Dir(draftPath), quarantineMetaFile))
	_ = os.Remove(filepath.Dir(draftPath))
	return activePath, true, nil
}
