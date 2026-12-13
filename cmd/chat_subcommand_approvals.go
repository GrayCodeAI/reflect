package cmd

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

// approvalsSubcommand implements /approvals: inspection and late decisions
// for the persisted pending approvals (approval-as-data, P1-2) that live
// in the session store. Records are saved before the user is prompted and
// survive a crash/interrupt, but until now nothing in the TUI could list
// or clear them — they were invisible until their 5-minute TTL expired.
// This is a TUI-only surface by design: it needs the live session's
// PermissionService (store + session id + current policy version), which
// line mode has no interactive session for and print/exec mode never
// dispatches slash commands through. A bare `reflect approvals` CLI was
// assessed and skipped (see docs/plans/top20-improve3-batch-d.md).
//
// Actions:
//
//	/approvals                       list persisted records (read-only)
//	/approvals approve <tool-call>   record approval for a pending record
//	/approvals reject <tool-call>    delete one record
//	/approvals reject-all            delete every persisted record
//
// Approve/reject here never execute the original tool call (records bind
// only the args hash, not the args). Approving marks the record approved
// so a replay honors it through ResumePendingApproval — which still
// revalidates the exact args hash + policy at replay time and re-prompts
// on any mismatch.
type approvalsSubcommand struct{}

func (a *approvalsSubcommand) Name() string      { return "approvals" }
func (a *approvalsSubcommand) Aliases() []string { return nil }
func (a *approvalsSubcommand) Description() string {
	return "list persisted pending approvals; approve/reject by tool-call id, or reject-all"
}

func (a *approvalsSubcommand) Usage() string {
	return "/approvals [approve|reject <tool-call-id>|reject-all]"
}

const approvalsUsage = "Usage: /approvals [approve|reject <tool-call-id>|reject-all]"

func (a *approvalsSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if m == nil || m.session == nil || m.session.PermSvc() == nil {
		if m != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: "No active session."})
		}
		return m, nil
	}
	perms := m.session.PermSvc()
	action := "list"
	if len(args) > 0 {
		action = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch action {
	case "", "list", "show", "status":
		recs, err := perms.PendingApprovals()
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: formatPendingApprovals(recs, time.Now().UTC())})
		return m, nil
	case "approve":
		id := approvalsTargetID(args)
		if id == "" {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /approvals approve <tool-call-id>"})
			return m, nil
		}
		// args=nil: raw tool args are not stored (only their hash), so
		// exact-args revalidation is deferred to replay via
		// ResumePendingApproval. ApprovePendingApproval still rechecks
		// integrity, expiry, and policy version before recording.
		rec, reason, err := perms.ApprovePendingApproval(id, nil)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		if reason != "" {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Approval not recorded for %s: %s. The stale record was removed; a replay will re-prompt.", id, reason)})
			return m, nil
		}
		msg := fmt.Sprintf("Approved pending approval %s (%s). It will be honored on replay only if the exact args and policy still match; otherwise it re-prompts.", id, rec.ToolName)
		m.messages = append(m.messages, displayMsg{role: "system", content: msg + "\n\n" + approvalsListAfterAction(perms)})
		return m, nil
	case "reject":
		id := approvalsTargetID(args)
		if id == "" {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /approvals reject <tool-call-id>"})
			return m, nil
		}
		removed, err := perms.RejectPendingApproval(id)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		if !removed {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("No persisted pending approval for tool call %q.", id)})
			return m, nil
		}
		msg := fmt.Sprintf("Rejected pending approval %s. A replay of that call will re-prompt, never honor the old record.", id)
		m.messages = append(m.messages, displayMsg{role: "system", content: msg + "\n\n" + approvalsListAfterAction(perms)})
		return m, nil
	case "reject-all", "rejectall", "reject_all":
		n, err := perms.RejectAllPendingApprovals()
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Rejected all persisted pending approvals (%d removed).", n)})
		return m, nil
	default:
		m.messages = append(m.messages, displayMsg{role: "error", content: approvalsUsage})
		return m, nil
	}
}

// approvalsTargetID returns the tool-call id argument for approve/reject,
// or "" when missing (the caller renders usage). Extra tokens are ignored:
// tool-call ids never contain spaces.
func approvalsTargetID(args []string) string {
	if len(args) < 2 {
		return ""
	}
	return strings.TrimSpace(args[1])
}

func approvalsListAfterAction(perms interface {
	PendingApprovals() ([]safety.PendingApproval, error)
},
) string {
	recs, err := perms.PendingApprovals()
	if err != nil {
		return fmt.Sprintf("Pending approvals unavailable: %v", err)
	}
	return formatPendingApprovals(recs, time.Now().UTC())
}

// formatPendingApprovals renders the read-only listing. It shows only the
// args hash (short form) — raw args are never stored, so there is nothing
// else to leak. Pure function of the records + now for testability.
func formatPendingApprovals(recs []safety.PendingApproval, now time.Time) string {
	if len(recs) == 0 {
		return "No persisted pending approvals for this session."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Persisted pending approvals (%d):", len(recs))
	for _, rec := range recs {
		id := rec.ToolCallID
		if id == "" {
			id = "(no tool call id)"
		}
		expires := "never"
		expired := ""
		if rec.ExpiresAt != nil {
			expires = rec.ExpiresAt.UTC().Format(time.RFC3339)
			if now.After(*rec.ExpiresAt) {
				expired = " expired"
			}
		}
		fmt.Fprintf(&b, "\n- %s tool=%s status=%s args_sha256=%s created=%s expires=%s%s",
			id, rec.ToolName, rec.Status, shortArgsHash(rec.ArgsHash),
			rec.CreatedAt.UTC().Format(time.RFC3339), expires, expired)
	}
	b.WriteString("\n" + approvalsUsage)
	return b.String()
}

func shortArgsHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	if hash == "" {
		return "(none)"
	}
	return hash
}

func init() {
	subcommandRegistry.Register(&approvalsSubcommand{})
}
