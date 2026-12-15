// Package superagent implements the core autonomous trigger-mandate-ticket
// domain workflow ported from deepseek-ai/dsh-superagent-prototype.
package superagent

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type Strength string

const (
	StrengthExplicit Strength = "explicit"
	StrengthInferred Strength = "inferred"
)

type DecisionKind string

const (
	DecisionAccept   DecisionKind = "accept"
	DecisionRecorded DecisionKind = "recorded" // dry-run / record-only mode
	DecisionIgnore   DecisionKind = "ignore"
	DecisionStop     DecisionKind = "stop"
)

type ReportKind string

const (
	ReportProgress ReportKind = "progress"
	ReportWaiting  ReportKind = "waiting"
	ReportReady    ReportKind = "ready"
	ReportBlocked  ReportKind = "blocked"
	ReportFailed   ReportKind = "failed"
	ReportDropped  ReportKind = "dropped"
)

type AcceptMode string

const (
	ModeRecordOnly AcceptMode = "record_only"
	ModeActive     AcceptMode = "active"
)

// Trigger is an immutable inbound work event (e.g. GitHub mention/comment/webhook).
type Trigger struct {
	TriggerID       string    `json:"trigger_id"`
	Source          string    `json:"source"`
	ThreadID        string    `json:"thread_id"`
	Actor           string    `json:"actor"`
	Text            string    `json:"text"`
	ExplicitMention bool      `json:"explicit_mention"`
	ReceivedAt      time.Time `json:"received_at"`
}

// Policy defines versioned admission & proactive rules for intake evaluation.
type Policy struct {
	Version       int             `json:"version"`
	AllowedActors map[string]bool `json:"allowed_actors,omitempty"`
	AllowUnlisted bool            `json:"allow_unlisted,omitempty"`
	AcceptMode    AcceptMode      `json:"accept_mode"`
}

// Mandate captures the immutable authorization bound to a Ticket.
type Mandate struct {
	PolicyVersion int      `json:"policy_version"`
	Strength      Strength `json:"strength"`
	Scope         string   `json:"scope"`
	Requester     string   `json:"requester"`
}

// Report is a structured progress/attention update emitted by an assignment.
type Report struct {
	Kind      ReportKind `json:"kind"`
	Summary   string     `json:"summary"`
	Question  string     `json:"question,omitempty"`
	Timestamp time.Time  `json:"timestamp"`
}

// Assignment binds a Ticket to one execution session/directory attempt.
type Assignment struct {
	ID         string    `json:"id"`
	SessionID  string    `json:"session_id"`
	Directory  string    `json:"directory,omitempty"`
	Status     string    `json:"status"` // "pending" | "running" | "ended"
	StartedAt  time.Time `json:"started_at"`
	LatestNote string    `json:"latest_note,omitempty"`
}

// Ticket tracks one unit of authorized work from intake through completion/stop.
type Ticket struct {
	ID            string       `json:"id"`
	OriginTrigger string       `json:"origin_trigger"`
	ThreadID      string       `json:"thread_id"`
	Mandate       Mandate      `json:"mandate"`
	Open          bool         `json:"open"`
	StoppedByUser bool         `json:"stopped_by_user,omitempty"`
	StopReason    string       `json:"stop_reason,omitempty"`
	Assignments   []Assignment `json:"assignments,omitempty"`
	LatestReport  *Report      `json:"latest_report,omitempty"`
	FollowUps     []Trigger    `json:"follow_ups,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
	UpdatedAt     time.Time    `json:"updated_at"`
}

// IntakeOutcome summarizes how Engine handled an inbound Trigger.
type IntakeOutcome struct {
	Duplicate bool         `json:"duplicate,omitempty"`
	RoutedTo  string       `json:"routed_to_ticket,omitempty"`
	Decision  DecisionKind `json:"decision"`
	TicketID  string       `json:"ticket_id,omitempty"`
	Reason    string       `json:"reason,omitempty"`
}

// AttentionItem highlights only tickets that wait on a human decision or report.
type AttentionItem struct {
	TicketID string     `json:"ticket_id"`
	ThreadID string     `json:"thread_id"`
	Kind     ReportKind `json:"kind"`
	Question string     `json:"question,omitempty"`
	Summary  string     `json:"summary"`
	Since    time.Time  `json:"since"`
}

// Engine implements dsh-superagent's serialized trigger -> gate/mandate -> ticket -> attention loop.
type Engine struct {
	mu          sync.Mutex
	policy      Policy
	store       Store
	seenTrigger map[string]bool
	tickets     map[string]*Ticket
	threads     map[string][]string // threadID -> subscribed ticket IDs
	nextTicket  int
	nextAssign  int
}

// NewEngine creates an Engine with the initial admission policy.
func NewEngine(policy Policy) *Engine {
	if policy.Version <= 0 {
		policy.Version = 1
	}
	if policy.AcceptMode == "" {
		policy.AcceptMode = ModeRecordOnly
	}
	return &Engine{
		policy:      policy,
		seenTrigger: make(map[string]bool),
		tickets:     make(map[string]*Ticket),
		threads:     make(map[string][]string),
	}
}

// SetPolicy updates admission rules cleanly without canceling active mandates.
func (e *Engine) SetPolicy(p Policy) {
	e.mu.Lock()
	if p.Version <= e.policy.Version {
		p.Version = e.policy.Version + 1
	}
	if p.AcceptMode == "" {
		p.AcceptMode = e.policy.AcceptMode
	}
	e.policy = p
	e.mu.Unlock()
}

// Receive evaluates an inbound Trigger idempotently: routes thread follow-ups
// to existing non-stopped subscribed tickets, or gates + opens a new Ticket.
func (e *Engine) Receive(t Trigger) IntakeOutcome {
	e.mu.Lock()
	defer e.mu.Unlock()

	if t.TriggerID == "" {
		return IntakeOutcome{Decision: DecisionIgnore, Reason: "missing trigger_id"}
	}
	if e.seenTrigger[t.TriggerID] {
		return IntakeOutcome{Duplicate: true, Decision: DecisionIgnore, Reason: "duplicate trigger"}
	}
	e.seenTrigger[t.TriggerID] = true
	if t.ReceivedAt.IsZero() {
		t.ReceivedAt = time.Now()
	}

	// Fan-out to active subscribed tickets on this Thread (excluding user-stopped ones).
	if subs := e.threads[t.ThreadID]; len(subs) > 0 && !t.ExplicitMention {
		for _, tid := range subs {
			tk := e.tickets[tid]
			if tk != nil && !tk.StoppedByUser {
				tk.Open = true // human follow-up resumes ended un-stopped ticket under original mandate
				tk.FollowUps = append(tk.FollowUps, t)
				tk.UpdatedAt = t.ReceivedAt
				return IntakeOutcome{
					RoutedTo: tid,
					Decision: DecisionAccept,
					TicketID: tid,
					Reason:   "subscribed thread follow-up",
				}
			}
		}
	}

	// Deterministic gate check.
	if !e.policy.AllowUnlisted && !e.policy.AllowedActors[t.Actor] {
		return IntakeOutcome{Decision: DecisionIgnore, Reason: fmt.Sprintf("actor %q not in allowlist", t.Actor)}
	}
	if e.policy.AcceptMode == ModeRecordOnly {
		return IntakeOutcome{Decision: DecisionRecorded, Reason: "recorded in record_only mode"}
	}

	strength := StrengthInferred
	if t.ExplicitMention {
		strength = StrengthExplicit
	}
	e.nextTicket++
	tid := fmt.Sprintf("ticket-%d", e.nextTicket)
	tk := &Ticket{
		ID:            tid,
		OriginTrigger: t.TriggerID,
		ThreadID:      t.ThreadID,
		Mandate: Mandate{
			PolicyVersion: e.policy.Version,
			Strength:      strength,
			Scope:         strings.TrimSpace(t.Text),
			Requester:     t.Actor,
		},
		Open:      true,
		CreatedAt: t.ReceivedAt,
		UpdatedAt: t.ReceivedAt,
	}
	e.tickets[tid] = tk
	e.threads[t.ThreadID] = append(e.threads[t.ThreadID], tid)
	e.persistLocked()
	return IntakeOutcome{Decision: DecisionAccept, TicketID: tid, Reason: "mandate granted"}
}

// StartAssignment records a running execution assignment on ticketID.
func (e *Engine) StartAssignment(ticketID, sessionID, dir string) (Assignment, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	tk, ok := e.tickets[ticketID]
	if !ok {
		return Assignment{}, fmt.Errorf("superagent: unknown ticket %q", ticketID)
	}
	if tk.StoppedByUser {
		return Assignment{}, fmt.Errorf("superagent: ticket %q was stopped by user", ticketID)
	}
	e.nextAssign++
	a := Assignment{
		ID:        fmt.Sprintf("assign-%d", e.nextAssign),
		SessionID: sessionID,
		Directory: dir,
		Status:    "running",
		StartedAt: time.Now(),
	}
	tk.Assignments = append(tk.Assignments, a)
	tk.UpdatedAt = a.StartedAt
	return a, nil
}

// RecordReport updates a Ticket's latest structured Report and lifecycle.
func (e *Engine) RecordReport(ticketID string, r Report) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	tk, ok := e.tickets[ticketID]
	if !ok {
		return fmt.Errorf("superagent: unknown ticket %q", ticketID)
	}
	if r.Timestamp.IsZero() {
		r.Timestamp = time.Now()
	}
	cp := r
	tk.LatestReport = &cp
	tk.UpdatedAt = r.Timestamp
	if len(tk.Assignments) > 0 {
		last := &tk.Assignments[len(tk.Assignments)-1]
		last.LatestNote = r.Summary
		if r.Kind == ReportReady || r.Kind == ReportFailed || r.Kind == ReportDropped {
			last.Status = "ended"
		}
	}
	if r.Kind == ReportReady || r.Kind == ReportDropped {
		tk.Open = false
	}
	e.persistLocked()
	return nil
}

// StopTicket permanently withdraws the Ticket's Mandate so future follow-ups cannot reopen it.
func (e *Engine) StopTicket(ticketID, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	tk, ok := e.tickets[ticketID]
	if !ok {
		return fmt.Errorf("superagent: unknown ticket %q", ticketID)
	}
	tk.Open = false
	tk.StoppedByUser = true
	tk.StopReason = strings.TrimSpace(reason)
	tk.UpdatedAt = time.Now()
	e.persistLocked()
	return nil
}

// AttentionQueue returns only Tickets requiring human response (`waiting`,
// `blocked`, `failed`), leaving healthy quiet/completed tickets hidden.
func (e *Engine) AttentionQueue() []AttentionItem {
	e.mu.Lock()
	defer e.mu.Unlock()
	var items []AttentionItem
	for _, tk := range e.tickets {
		if tk.StoppedByUser || tk.LatestReport == nil {
			continue
		}
		k := tk.LatestReport.Kind
		if k != ReportWaiting && k != ReportBlocked && k != ReportFailed {
			continue
		}
		items = append(items, AttentionItem{
			TicketID: tk.ID,
			ThreadID: tk.ThreadID,
			Kind:     k,
			Question: tk.LatestReport.Question,
			Summary:  tk.LatestReport.Summary,
			Since:    tk.LatestReport.Timestamp,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].TicketID < items[j].TicketID })
	return items
}

// Ticket returns a copy of ticketID if present.
func (e *Engine) Ticket(ticketID string) (Ticket, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	tk, ok := e.tickets[ticketID]
	if !ok {
		return Ticket{}, false
	}
	return *tk, true
}
