package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
)

// Classifier-audit persistence (improve2 batch C, audit4 candidate 4).
//
// Every classifier-stage decision is recorded in the engine's in-memory
// ring (the /autonomy audit surface). This file mirrors the quota-alert
// seam (Session.recordUsageAudit): the PermissionService forwards each
// audited decision to the session's tamper-evident security log as a
// `classifier_decision` entry, so the decision data accumulated for a
// future default-on verdict survives restart. The ring remains the
// display surface; the log is the durable record.
//
// Gating: there is no separate env gate. Decisions only exist while
// classifier auto is enabled (settings + REFLECT_CLASSIFIER_AUTO=1 at
// the host wiring boundary) and a call reaches the execution-stage
// classifier, so appends happen exactly when a decision is audited —
// the same unconditional-when-fired semantics as quota alerts.
// Disabled and preview evaluations write nothing. Evaluation sessions
// are skipped, mirroring recordUsageAudit.

// SetClassifierAuditSink installs (or, with nil, removes) the sink that
// receives every classifier-stage audit entry from the underlying
// engine. Session construction installs recordClassifierDecision here;
// the sink is reinstalled when WithEngine replaces the engine.
func (s *PermissionService) SetClassifierAuditSink(fn func(safety.ClassifierAuditEntry)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.classifierAuditSink = fn
	if fn == nil {
		if s.perm != nil {
			s.perm.OnClassifierDecision = nil
		}
		return
	}
	s.installClassifierAuditSinkLocked()
}

// installClassifierAuditSinkLocked wires the stored sink onto the live
// engine. Caller holds s.mu. A nil sink leaves the engine's hook as-is
// (explicit removal goes through SetClassifierAuditSink(nil)).
func (s *PermissionService) installClassifierAuditSinkLocked() {
	if s == nil || s.perm == nil || s.classifierAuditSink == nil {
		return
	}
	s.perm.OnClassifierDecision = s.classifierAuditSink
}

// recordClassifierDecision appends one classifier-stage decision to the
// session's tamper-evident security log (skipped for eval sessions,
// mirroring recordUsageAudit). The detail is hash-only by construction:
// ClassifierAuditEntry carries the SHA-256 args hash, never raw
// arguments, so a secret in tool args cannot appear here. Append
// failures are dropped by securityLog.record (fail-open): persistence
// must never affect the permission decision that produced the entry.
func (s *Session) recordClassifierDecision(entry safety.ClassifierAuditEntry) {
	if s == nil || s.evalStateDir != "" {
		return
	}
	severity := securitylog.SeverityWarning
	if entry.Verdict == "approve" {
		severity = securitylog.SeverityInfo
	}
	s.secLog().record(severity, classifierDecisionEventType, formatClassifierDecisionDetail(entry), entry.Tool, s.executionGraphSessionID())
}

// formatClassifierDecisionDetail renders the hash-only security-log
// detail for one classifier decision: verdict, reason, model, latency
// and args hash. The tool travels in the event's Tool field.
func formatClassifierDecisionDetail(entry safety.ClassifierAuditEntry) string {
	model := entry.ModelID
	if model == "" {
		model = "-"
	}
	return fmt.Sprintf("verdict=%s reason=%s model=%s latency=%s args_hash=%s",
		entry.Verdict, entry.Reason, model, entry.Latency, entry.ArgsHash)
}

// Historical classifier-decision readback (improve4 batch B).
//
// The security log is the durable record (see above); these helpers
// read it back for `/autonomy audit history` without touching the
// in-memory ring. The parser strictly inverts
// formatClassifierDecisionDetail: five whitespace-separated
// key=value fields in order, parseable latency, non-empty
// verdict/reason/args_hash. Anything else (foreign event types,
// malformed or hand-edited details) is skipped, never surfaced.

const (
	// classifierDecisionEventType is the security-log Type written by
	// recordClassifierDecision and filtered on by the readback parser.
	classifierDecisionEventType = "classifier_decision"

	// Bounds for readback: n<=0 means the default (matching the ring
	// Format(50) used by AuditLog); larger requests are capped so a
	// huge log cannot flood the TUI.
	defaultClassifierAuditHistoryN = 50
	maxClassifierAuditHistoryN     = 500
)

// ClassifierDecisionRecord is one parsed classifier_decision security
// log entry. Time/Tool/Seq come from the log event; the rest from the
// hash-only detail. ModelID is "" when the detail carried "-" (the
// formatter's empty-model rendering), mirroring ClassifierAuditEntry.
type ClassifierDecisionRecord struct {
	Time     time.Time
	Seq      uint64
	Tool     string
	Verdict  string
	Reason   string
	ModelID  string
	Latency  time.Duration
	ArgsHash string
}

// parseClassifierDecisionDetail inverts formatClassifierDecisionDetail.
// ok is false for any detail that does not match the formatter's exact
// five-field shape — callers skip such entries.
func parseClassifierDecisionDetail(detail string) (ClassifierDecisionRecord, bool) {
	fields := strings.Fields(detail)
	if len(fields) != 5 {
		return ClassifierDecisionRecord{}, false
	}
	prefixes := [5]string{"verdict=", "reason=", "model=", "latency=", "args_hash="}
	values := [5]string{}
	for i, prefix := range prefixes {
		if !strings.HasPrefix(fields[i], prefix) {
			return ClassifierDecisionRecord{}, false
		}
		values[i] = strings.TrimPrefix(fields[i], prefix)
	}
	if values[0] == "" || values[1] == "" || values[4] == "" {
		return ClassifierDecisionRecord{}, false
	}
	latency, err := time.ParseDuration(values[3])
	if err != nil {
		return ClassifierDecisionRecord{}, false
	}
	model := values[2]
	if model == "-" {
		model = ""
	}
	return ClassifierDecisionRecord{
		Verdict:  values[0],
		Reason:   values[1],
		ModelID:  model,
		Latency:  latency,
		ArgsHash: values[4],
	}, true
}

// boundClassifierAuditHistoryN resolves a requested history bound:
// non-positive means the default, oversized requests are capped.
func boundClassifierAuditHistoryN(n int) int {
	if n <= 0 {
		return defaultClassifierAuditHistoryN
	}
	if n > maxClassifierAuditHistoryN {
		return maxClassifierAuditHistoryN
	}
	return n
}

// ClassifierDecisionHistoryFromEvents extracts classifier_decision
// records from security log events in chronological order (oldest
// first, matching classifierAuditLog.Recent), keeping only the most
// recent n. Foreign event types and malformed details are skipped.
func ClassifierDecisionHistoryFromEvents(events []securitylog.Event, n int) []ClassifierDecisionRecord {
	n = boundClassifierAuditHistoryN(n)
	var out []ClassifierDecisionRecord
	for _, ev := range events {
		if ev.Type != classifierDecisionEventType {
			continue
		}
		rec, ok := parseClassifierDecisionDetail(ev.Detail)
		if !ok {
			continue
		}
		rec.Time = ev.Timestamp
		rec.Seq = ev.Seq
		rec.Tool = ev.Tool
		out = append(out, rec)
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// securityLogDir resolves the directory ClassifierAuditHistory reads:
// the session's configured security log dir, or the default — the same
// resolution securityLog.record uses at append time.
func (s *Session) securityLogDir() string {
	if s == nil {
		return securitylog.DefaultDir()
	}
	sl := s.secLog()
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if sl.dir != "" {
		return sl.dir
	}
	return securitylog.DefaultDir()
}

// ClassifierAuditHistory reads the session's security log and returns
// the most recent n parsed classifier_decision records in
// chronological order. An absent log is empty history, not an error
// (securitylog.Entries returns nil, nil for a missing file); a corrupt
// log surfaces the read error alongside whatever parsed before it.
func (s *Session) ClassifierAuditHistory(n int) ([]ClassifierDecisionRecord, error) {
	if s == nil {
		return nil, nil
	}
	events, err := securitylog.Entries(s.securityLogDir())
	records := ClassifierDecisionHistoryFromEvents(events, n)
	if err != nil {
		return records, err
	}
	return records, nil
}

// ClassifierAuditHistoryText renders ClassifierAuditHistory(n) in the
// ring Format's field order (timestamp, tool, verdict, reason, model,
// latency, args hash), with a full date+time because history spans
// restarts. This is the text behind `/autonomy audit history [N]`;
// plain `/autonomy audit` (the ring) is unchanged.
func (s *Session) ClassifierAuditHistoryText(n int) string {
	records, err := s.ClassifierAuditHistory(n)
	if err != nil {
		return fmt.Sprintf("Classifier audit history unavailable: %v", err)
	}
	if len(records) == 0 {
		return "No classifier decisions in security log history yet."
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Classifier Audit History (last %d):\n", len(records)))
	for _, e := range records {
		model := e.ModelID
		if model == "" {
			model = "-"
		}
		b.WriteString(fmt.Sprintf("  [%s] %s verdict=%s reason=%s model=%s latency=%s args_sha256=%s\n",
			e.Time.Format("2006-01-02 15:04:05"), e.Tool, e.Verdict, e.Reason, model, e.Latency, e.ArgsHash))
	}
	return strings.TrimRight(b.String(), "\n")
}
