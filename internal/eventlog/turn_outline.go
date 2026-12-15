package eventlog

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	turnOutlinePromptLimit   = 50
	turnOutlineResponseLimit = 120
)

// TurnOutlineEntry summarizes a single conversation turn in log order.
// Ported from DeepSeek-Harness session-turn-outline.
type TurnOutlineEntry struct {
	Turn       int       `json:"turn"`
	Seq        uint64    `json:"seq"`
	Prompt     string    `json:"prompt"`
	Response   string    `json:"response"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	EndedAt    time.Time `json:"ended_at,omitempty"`
	DurationMs int64     `json:"duration_ms,omitempty"`
	ToolCalls  int       `json:"tool_calls,omitempty"`
}

// TurnStatsSummary captures aggregate session metrics for client/UI stats.
// Ported from DeepSeek-Harness experimental/client-ui-stats.
type TurnStatsSummary struct {
	Turns             int     `json:"turns"`
	Steps             int     `json:"steps"`
	ToolCalls         int     `json:"tool_calls"`
	Compactions       int     `json:"compactions"`
	TotalDurationMs   int64   `json:"total_duration_ms"`
	AvgTurnDurationMs int64   `json:"avg_turn_duration_ms"`
	TokensPerSec      float64 `json:"tokens_per_sec,omitempty"`
}

// TurnOutlineSnapshot pairs chronological turn summaries with aggregate UI stats.
type TurnOutlineSnapshot struct {
	Turns []TurnOutlineEntry `json:"turns"`
	Stats TurnStatsSummary   `json:"stats"`
}

// ProjectTurnOutline folds an in-memory Event slice into turn outlines and stats.
func ProjectTurnOutline(events []Event) TurnOutlineSnapshot {
	snap := TurnOutlineSnapshot{
		Turns: []TurnOutlineEntry{},
	}
	draft := ""
	for _, ev := range events {
		switch ev.Type {
		case TurnStart:
			turn := extractTurnNumber(ev.Data)
			if len(snap.Turns) > 0 && turn <= snap.Turns[len(snap.Turns)-1].Turn {
				continue
			}
			snap.Turns = append(snap.Turns, TurnOutlineEntry{
				Turn:      turn,
				Seq:       ev.Seq,
				StartedAt: ev.At,
			})
			draft = ""
		case StepStart:
			snap.Stats.Steps++
		case ToolCall:
			snap.Stats.ToolCalls++
			if len(snap.Turns) > 0 {
				snap.Turns[len(snap.Turns)-1].ToolCalls++
			}
		case CompactionEnd, SessionCompacted:
			snap.Stats.Compactions++
		case UserMessage:
			if len(snap.Turns) == 0 {
				continue
			}
			cur := &snap.Turns[len(snap.Turns)-1]
			if cur.Prompt != "" {
				continue
			}
			txt := extractMessageText(ev.Data)
			if preview := clipOutlineText(txt, turnOutlinePromptLimit); preview != "" {
				cur.Prompt = preview
			}
		case AssistantMsg:
			txt := extractMessageText(ev.Data)
			if preview := clipOutlineText(txt, turnOutlineResponseLimit); preview != "" {
				draft = preview
			}
		case TurnEnd:
			if len(snap.Turns) == 0 {
				continue
			}
			cur := &snap.Turns[len(snap.Turns)-1]
			if draft != "" && cur.Response == "" {
				cur.Response = draft
			}
			cur.EndedAt = ev.At
			if !cur.StartedAt.IsZero() && !cur.EndedAt.Before(cur.StartedAt) {
				dur := cur.EndedAt.Sub(cur.StartedAt).Milliseconds()
				cur.DurationMs = dur
				snap.Stats.TotalDurationMs += dur
			}
			draft = ""
		}
	}
	if len(snap.Turns) > 0 && snap.Turns[len(snap.Turns)-1].Response == "" && draft != "" {
		snap.Turns[len(snap.Turns)-1].Response = draft
	}
	snap.Stats.Turns = len(snap.Turns)
	if snap.Stats.Turns > 0 && snap.Stats.TotalDurationMs > 0 {
		snap.Stats.AvgTurnDurationMs = snap.Stats.TotalDurationMs / int64(snap.Stats.Turns)
	}
	return snap
}

// ProjectTurnOutlineFromWire decodes wire events and projects TurnOutlineSnapshot.
func ProjectTurnOutlineFromWire(wire []WireEvent) TurnOutlineSnapshot {
	events := make([]Event, 0, len(wire))
	for _, w := range wire {
		ev := Event{Type: w.Type, Seq: w.Seq, At: w.At}
		if len(w.Data) > 0 {
			var anyMap map[string]any
			if json.Unmarshal(w.Data, &anyMap) == nil {
				ev.Data = anyMap
			}
		}
		events = append(events, ev)
	}
	return ProjectTurnOutline(events)
}

func extractTurnNumber(data any) int {
	switch d := data.(type) {
	case BoundaryFact:
		return d.Turn
	case *BoundaryFact:
		if d != nil {
			return d.Turn
		}
	case map[string]any:
		if v, ok := d["turn"].(float64); ok {
			return int(v)
		}
	}
	return 0
}

func extractMessageText(data any) string {
	switch d := data.(type) {
	case Message:
		return d.Content
	case *Message:
		if d != nil {
			return d.Content
		}
	case map[string]any:
		if c, ok := d["content"].(string); ok {
			return c
		}
	}
	return ""
}

func clipOutlineText(text string, limit int) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return ""
	}
	norm := strings.Join(fields, " ")
	if utf8.RuneCountInString(norm) <= limit {
		return norm
	}
	runes := []rune(norm)
	if limit <= 1 {
		return "…"
	}
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}
