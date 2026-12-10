package engine

import (
	"fmt"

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
	s.secLog().record(severity, "classifier_decision", formatClassifierDecisionDetail(entry), entry.Tool, s.executionGraphSessionID())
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
