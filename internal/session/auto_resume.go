package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// AutoResumePolicy matches DSH session-auto-resume startup policies.
type AutoResumePolicy string

const (
	AutoResumeResume AutoResumePolicy = "resume"
	AutoResumeAsk    AutoResumePolicy = "ask"
	AutoResumeOff    AutoResumePolicy = "off"
)

// AutoResumeConfig governs recovery of sessions interrupted mid-turn across
// daemon restarts, distinguishing settled runs from quick crash loops.
type AutoResumeConfig struct {
	Policy          AutoResumePolicy `json:"policy"`
	UnsettledPolicy AutoResumePolicy `json:"unsettled_policy"`
	SettleDuration  time.Duration    `json:"settle_duration"`
	SelectionLimit  int              `json:"selection_limit"`
}

// DefaultAutoResumeConfig matches DSH defaults.
func DefaultAutoResumeConfig() AutoResumeConfig {
	return AutoResumeConfig{
		Policy:          AutoResumeResume,
		UnsettledPolicy: AutoResumeAsk,
		SettleDuration:  60 * time.Second,
		SelectionLimit:  10,
	}
}

// InterruptedSessionCandidate identifies a persisted session whose latest
// recorded turn opened (`turn.start`) without a matching `turn.end`.
type InterruptedSessionCandidate struct {
	SessionID   string           `json:"session_id"`
	Title       string           `json:"title,omitempty"`
	OpenTurn    int              `json:"open_turn"`
	UpdatedAt   time.Time        `json:"updated_at"`
	Action      AutoResumePolicy `json:"action"`
	CWD         string           `json:"cwd,omitempty"`
	Interactive bool             `json:"interactive,omitempty"`
}

type runMarkerFile struct {
	StartedAt time.Time `json:"started_at"`
	Settled   bool      `json:"settled"`
}

// RecordProcessStart writes the startup settle marker and reports whether the
// previous process settled (survived >= settleDuration) before exiting.
func RecordProcessStart(settleDuration time.Duration) (previousSettled bool) {
	if settleDuration <= 0 {
		settleDuration = 60 * time.Second
	}
	markerPath := filepath.Join(storage.StateDir(), "auto_resume_marker.json")
	if raw, err := os.ReadFile(markerPath); err == nil {
		var prev runMarkerFile
		if json.Unmarshal(raw, &prev) == nil && !prev.StartedAt.IsZero() {
			previousSettled = prev.Settled || time.Since(prev.StartedAt) >= settleDuration
		}
	}
	cur, _ := json.Marshal(runMarkerFile{StartedAt: time.Now(), Settled: false})
	_ = os.MkdirAll(filepath.Dir(markerPath), 0o700)
	_ = os.WriteFile(markerPath, cur, 0o600)
	return previousSettled
}

// HasInterruptedTurn reports whether a session's event spine ended mid-turn
// (latest `turn.start` lacks a closing `turn.end`).
func HasInterruptedTurn(events []eventlog.WireEvent) (interrupted bool, turn int) {
	openTurn := 0
	isOpen := false
	for _, ev := range events {
		switch ev.Type {
		case eventlog.TurnStart:
			isOpen = true
			var bf eventlog.BoundaryFact
			if json.Unmarshal(ev.Data, &bf) == nil && bf.Turn > 0 {
				openTurn = bf.Turn
			} else {
				openTurn++
			}
		case eventlog.TurnEnd:
			isOpen = false
		}
	}
	return isOpen, openTurn
}

// DetectInterruptedSessions scans persisted sessions and returns candidates for
// startup auto-resume or user recovery prompts.
func DetectInterruptedSessions(cfg AutoResumeConfig, previousSettled bool) []InterruptedSessionCandidate {
	policy := cfg.Policy
	if !previousSettled {
		policy = cfg.UnsettledPolicy
	}
	if policy == AutoResumeOff {
		return nil
	}
	entries, err := List()
	if err != nil {
		return nil
	}
	var out []InterruptedSessionCandidate
	for _, entry := range entries {
		if entry.ParentSessionID != "" {
			continue
		}
		sess, err := Load(entry.ID)
		if err != nil || sess == nil {
			continue
		}
		interrupted, turn := HasInterruptedTurn(sess.Events)
		if !interrupted {
			continue
		}
		title := sess.Name
		if title == "" {
			title = entry.Preview
		}
		out = append(out, InterruptedSessionCandidate{
			SessionID: sess.ID,
			Title:     title,
			OpenTurn:  turn,
			UpdatedAt: sess.UpdatedAt,
			Action:    policy,
			CWD:       sess.CWD,
		})
	}
	return out
}
