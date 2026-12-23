package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/tool"
)

// FSObservationKind distinguishes a confirmed present file from confirmed absence.
type FSObservationKind string

const (
	FSObservationPresent FSObservationKind = "present"
	FSObservationAbsent  FSObservationKind = "absent"
)

// FSObservation records the last verified disk state of a path in a session.
type FSObservation struct {
	Kind        FSObservationKind
	Size        int64
	ModTimeNano int64
	ObservedAt  time.Time
}

func (o FSObservation) matches(info os.FileInfo) bool {
	if o.Kind != FSObservationPresent || info == nil || info.IsDir() {
		return false
	}
	return o.Size == info.Size() && o.ModTimeNano == info.ModTime().UnixNano()
}

// FSObservationTracker enforces DeepSeek-Harness fs-observation-policy rules
// (read-before-edit and CAS freshness checks across Read/Write/Edit/Patch/StrReplaceEditor).
type FSObservationTracker struct {
	mu                   sync.Mutex
	strictReadBeforeEdit bool
	observed             map[string]FSObservation
}

// NewFSObservationTracker creates an isolated per-session file observation tracker.
func NewFSObservationTracker(strictReadBeforeEdit bool) *FSObservationTracker {
	return &FSObservationTracker{
		strictReadBeforeEdit: strictReadBeforeEdit,
		observed:             make(map[string]FSObservation),
	}
}

// SetStrictReadBeforeEdit toggles whether Edit/MultiEdit/StructuredEdit/Patch
// reject edits on files that have never been Read in the session.
func (t *FSObservationTracker) SetStrictReadBeforeEdit(strict bool) {
	t.mu.Lock()
	t.strictReadBeforeEdit = strict
	t.mu.Unlock()
}

// StrictReadBeforeEdit reports whether unobserved edits are rejected.
func (t *FSObservationTracker) StrictReadBeforeEdit() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.strictReadBeforeEdit
}

// Reset drops all recorded observations.
func (t *FSObservationTracker) Reset() {
	t.mu.Lock()
	t.observed = make(map[string]FSObservation)
	t.mu.Unlock()
}

// Lookup returns the recorded observation for path (normalized), if any.
func (t *FSObservationTracker) Lookup(path string) (FSObservation, bool) {
	norm := normalizeObservationPath(path)
	if norm == "" {
		return FSObservation{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	obs, ok := t.observed[norm]
	return obs, ok
}

type fsTargetIntent int

const (
	intentObserve fsTargetIntent = iota
	intentWrite
	intentCreate
	intentEdit
)

type fsTargetSpec struct {
	path   string
	intent fsTargetIntent
}

// PreInterceptor enforces freshness and read-before-edit rules before tool execution.
func (t *FSObservationTracker) PreInterceptor() tool.InterceptFn {
	return tool.InterceptFn(func(ctx context.Context, req tool.ToolRequest, res *tool.ToolResult, next func() error) error {
		canon := canonicalToolName(req.Call.Name)
		targets := extractFSTargets(canon, req.Call.Arguments)
		if len(targets) == 0 {
			return next()
		}
		for _, target := range targets {
			if msg := t.checkPre(canon, target); msg != "" {
				return tool.ShortCircuitDeny(msg)
			}
		}
		return next()
	})
}

// PostInterceptor refreshes file presence/absence observations after reads and mutations.
func (t *FSObservationTracker) PostInterceptor() tool.InterceptFn {
	return tool.InterceptFn(func(ctx context.Context, req tool.ToolRequest, res *tool.ToolResult, next func() error) error {
		if res != nil {
			canon := canonicalToolName(req.Call.Name)
			targets := extractFSTargets(canon, req.Call.Arguments)
			for _, target := range targets {
				t.recordPost(canon, target, res.IsError, res.Output)
			}
		}
		return next()
	})
}

func (t *FSObservationTracker) checkPre(canon string, target fsTargetSpec) string {
	norm := normalizeObservationPath(target.path)
	if norm == "" {
		return ""
	}
	t.mu.Lock()
	obs, hasObs := t.observed[norm]
	strict := t.strictReadBeforeEdit
	t.mu.Unlock()

	switch target.intent {
	case intentWrite:
		if !hasObs {
			return ""
		}
		return checkStaleAgainstDisk(target.path, norm, obs)
	case intentCreate:
		if !hasObs {
			return ""
		}
		if obs.Kind == FSObservationPresent {
			return fmt.Sprintf("FS_ALREADY_EXISTS: %s was already observed as existing in this session", target.path)
		}
		return checkStaleAgainstDisk(target.path, norm, obs)
	case intentEdit:
		alwaysStrict := canon == "StrReplaceEditor"
		if !hasObs {
			if strict || alwaysStrict {
				return fmt.Sprintf("FS_NOT_OBSERVED: %s must be read or viewed before editing", target.path)
			}
			return ""
		}
		if obs.Kind == FSObservationAbsent {
			return fmt.Sprintf("FS_NOT_FOUND: cannot modify %s because it was observed absent", target.path)
		}
		return checkStaleAgainstDisk(target.path, norm, obs)
	default:
		return ""
	}
}

func checkStaleAgainstDisk(displayPath, normPath string, obs FSObservation) string {
	info, err := os.Stat(normPath)
	if obs.Kind == FSObservationAbsent {
		if err == nil {
			return fmt.Sprintf("STALE_FILE: %s was observed absent but now exists on disk; read it again before modifying", displayPath)
		}
		return ""
	}
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Sprintf("STALE_FILE: %s was removed from disk since it was last observed; read or verify before continuing", displayPath)
		}
		return ""
	}
	if info.IsDir() {
		return ""
	}
	if !obs.matches(info) {
		return fmt.Sprintf("STALE_FILE: %s changed on disk since last observation; read it again before modifying", displayPath)
	}
	return ""
}

func (t *FSObservationTracker) recordPost(canon string, target fsTargetSpec, isError bool, output string) {
	norm := normalizeObservationPath(target.path)
	if norm == "" {
		return
	}
	if isError {
		// Record confirmed absence only on pure read/view not-found responses so
		// later Write/create calls retain the create-if-absent contract.
		if target.intent == intentObserve && indicatesNotFound(output) {
			t.set(norm, FSObservation{Kind: FSObservationAbsent, ObservedAt: time.Now()})
		}
		return
	}
	info, err := os.Stat(norm)
	if err != nil {
		if os.IsNotExist(err) {
			t.set(norm, FSObservation{Kind: FSObservationAbsent, ObservedAt: time.Now()})
		}
		return
	}
	if info.IsDir() {
		return
	}
	t.set(norm, FSObservation{
		Kind:        FSObservationPresent,
		Size:        info.Size(),
		ModTimeNano: info.ModTime().UnixNano(),
		ObservedAt:  time.Now(),
	})
}

func (t *FSObservationTracker) set(norm string, obs FSObservation) {
	t.mu.Lock()
	t.observed[norm] = obs
	t.mu.Unlock()
}

func indicatesNotFound(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "fs_not_found") ||
		strings.Contains(lower, "file not found") ||
		strings.Contains(lower, "does not exist") ||
		strings.Contains(lower, "no such file")
}

func extractFSTargets(canon string, args map[string]interface{}) []fsTargetSpec {
	if args == nil {
		return nil
	}
	path := extractArgString(args, "path", "file_path", "file")
	switch canon {
	case "Read", "Outline":
		if path == "" {
			return nil
		}
		return []fsTargetSpec{{path: path, intent: intentObserve}}
	case "Write":
		if path == "" {
			return nil
		}
		return []fsTargetSpec{{path: path, intent: intentWrite}}
	case "SmartCreate":
		if path == "" {
			return nil
		}
		return []fsTargetSpec{{path: path, intent: intentCreate}}
	case "Edit", "MultiEdit", "StructuredEdit", "Delete":
		if path == "" {
			return nil
		}
		return []fsTargetSpec{{path: path, intent: intentEdit}}
	case "StrReplaceEditor":
		if path == "" {
			return nil
		}
		cmd, _ := args["command"].(string)
		switch cmd {
		case "view":
			return []fsTargetSpec{{path: path, intent: intentObserve}}
		case "create":
			return []fsTargetSpec{{path: path, intent: intentCreate}}
		case "str_replace", "insert":
			return []fsTargetSpec{{path: path, intent: intentEdit}}
		default:
			return nil
		}
	case "Patch":
		patchStr, _ := args["patch"].(string)
		return extractPatchFSTargets(patchStr)
	default:
		return nil
	}
}

func extractArgString(args map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if raw, ok := args[k]; ok {
			if s, ok := raw.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func extractPatchFSTargets(patch string) []fsTargetSpec {
	if strings.TrimSpace(patch) == "" {
		return nil
	}
	var out []fsTargetSpec
	for _, line := range strings.Split(patch, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "*** Create File: "), strings.HasPrefix(line, "*** Add File: "):
			_, p, _ := strings.Cut(line, ": ")
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, fsTargetSpec{path: p, intent: intentCreate})
			}
		case strings.HasPrefix(line, "*** Update File: "):
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: "))
			if p != "" {
				out = append(out, fsTargetSpec{path: p, intent: intentEdit})
			}
		case strings.HasPrefix(line, "*** Delete File: "):
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File: "))
			if p != "" {
				out = append(out, fsTargetSpec{path: p, intent: intentEdit})
			}
		case strings.HasPrefix(line, "*** Move to: "):
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Move to: "))
			if p != "" {
				out = append(out, fsTargetSpec{path: p, intent: intentCreate})
			}
		}
	}
	return out
}

func normalizeObservationPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	if rdir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(rdir, filepath.Base(abs))
	}
	return abs
}
