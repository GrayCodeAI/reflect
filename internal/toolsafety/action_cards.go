package toolsafety

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync"
)

var actionCardFenceRe = regexp.MustCompile("(?s)```action-card[ \\t]*\\r?\\n(.*?)\\r?\\n```")

// ActionCardProposal captures one validated post-answer action card extracted
// from an assistant message. Ported from DSH interaction/action-cards.
type ActionCardProposal struct {
	CardID  string         `json:"card_id"`
	Turn    int            `json:"turn"`
	Action  string         `json:"action"`
	Title   string         `json:"title"`
	Brief   string         `json:"brief"`
	Details map[string]any `json:"details"`
}

// ActionCardDecision records a user choice on an ActionCardProposal.
type ActionCardDecision struct {
	CardID string         `json:"card_id"`
	Action string         `json:"action"`
	Phase  string         `json:"phase"` // "accepted" | "dismissed" | "completed"
	Data   map[string]any `json:"data,omitempty"`
}

// ExtractFirstActionCard extracts the first valid fenced ```action-card JSON
// block from answerMarkdown, ignoring malformed or incomplete blocks.
func ExtractFirstActionCard(turn int, messageID, answerMarkdown string) (ActionCardProposal, bool) {
	if strings.TrimSpace(messageID) == "" {
		return ActionCardProposal{}, false
	}
	matches := actionCardFenceRe.FindAllStringSubmatch(answerMarkdown, -1)
	for _, m := range matches {
		var raw struct {
			Action  string         `json:"action"`
			Title   string         `json:"title"`
			Brief   string         `json:"brief"`
			Details map[string]any `json:"details"`
		}
		if err := json.Unmarshal([]byte(m[1]), &raw); err != nil {
			continue
		}
		if strings.TrimSpace(raw.Action) == "" || strings.TrimSpace(raw.Title) == "" || strings.TrimSpace(raw.Brief) == "" {
			continue
		}
		if raw.Details == nil {
			raw.Details = map[string]any{}
		}
		return ActionCardProposal{
			CardID:  messageID,
			Turn:    turn,
			Action:  strings.TrimSpace(raw.Action),
			Title:   strings.TrimSpace(raw.Title),
			Brief:   strings.TrimSpace(raw.Brief),
			Details: raw.Details,
		}, true
	}
	return ActionCardProposal{}, false
}

// ActionCardStore maintains per-session post-answer action cards and decisions.
type ActionCardStore struct {
	mu           sync.RWMutex
	isSubagent   bool
	admittedTurn int
	proposals    map[string]ActionCardProposal
	decisions    map[string]ActionCardDecision
}

// NewActionCardStore creates a card state container (disabled for subagents).
func NewActionCardStore(isSubagent bool) *ActionCardStore {
	return &ActionCardStore{
		isSubagent:   isSubagent,
		admittedTurn: -1,
		proposals:    make(map[string]ActionCardProposal),
		decisions:    make(map[string]ActionCardDecision),
	}
}

// AdmitAssistantAnswer extracts and records at most one action card per completed turn.
func (s *ActionCardStore) AdmitAssistantAnswer(turn int, messageID, markdown string, interrupted bool) (ActionCardProposal, bool) {
	if s == nil || s.isSubagent || interrupted {
		return ActionCardProposal{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if turn <= s.admittedTurn {
		return ActionCardProposal{}, false
	}
	prop, ok := ExtractFirstActionCard(turn, messageID, markdown)
	if !ok {
		return ActionCardProposal{}, false
	}
	s.admittedTurn = turn
	s.proposals[prop.CardID] = prop
	return prop, true
}

// Decide records a user decision for a known card proposal.
func (s *ActionCardStore) Decide(dec ActionCardDecision) bool {
	if s == nil || dec.CardID == "" || strings.TrimSpace(dec.Phase) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.proposals[dec.CardID]; !ok {
		return false
	}
	s.decisions[dec.CardID] = dec
	return true
}

// Snapshot returns current proposals and decisions.
func (s *ActionCardStore) Snapshot() (map[string]ActionCardProposal, map[string]ActionCardDecision) {
	if s == nil {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	props := make(map[string]ActionCardProposal, len(s.proposals))
	for k, v := range s.proposals {
		props[k] = v
	}
	decs := make(map[string]ActionCardDecision, len(s.decisions))
	for k, v := range s.decisions {
		decs[k] = v
	}
	return props, decs
}
