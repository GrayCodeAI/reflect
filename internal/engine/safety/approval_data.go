package safety

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// approval_data.go implements P1-2 approval-as-data: a pending human
// approval for one exact tool call is a serializable record instead of an
// in-process channel wait. The record is persisted in the session store
// (see engine.FilePendingApprovalStore) so a restart mid-prompt or between
// approval and execution can resume the turn. Before a persisted approval
// is honored it is revalidated: args hash, policy version, expiry, record
// integrity, and (when bound) the tamper-evident securitylog chain entry.
// Any mismatch fails closed to a fresh prompt (re-prompt), never to a
// silent allow.
//
// Merge note (P0-1 permission collapse): the record deliberately stores
// no tier enum. It stores PolicyVersion (a fingerprint over decision
// inputs) plus DecisionInputs (human-readable snapshot of those inputs at
// approval time). If the parallel tier-collapse renames or renumbers
// tiers, PolicyVersion() changes and stale records re-prompt instead of
// being honored under the wrong policy. Keep PolicyVersion() inputs in
// sync with whatever replaces Autonomy/DryRun/NeverAllow.

// PendingApprovalSchemaVersion is the on-disk schema of PendingApproval.
const PendingApprovalSchemaVersion = 1

// PendingApprovalStatus is the lifecycle state of a PendingApproval.
type PendingApprovalStatus string

const (
	ApprovalStatusPending  PendingApprovalStatus = "pending"
	ApprovalStatusApproved PendingApprovalStatus = "approved"
	ApprovalStatusRejected PendingApprovalStatus = "rejected"
)

// DecisionInputs captures the policy inputs that produced an Ask decision,
// stored (not just hashed) so a resumed record can be explained and so a
// tier rename does not make old records unparseable: only the fingerprint
// comparison gates honoring, and a mismatch simply re-prompts.
type DecisionInputs struct {
	Autonomy       string `json:"autonomy"`
	DryRun         bool   `json:"dry_run"`
	NeverAllowHash string `json:"never_allow_hash"`
	Governance     bool   `json:"governance"`
}

// PendingApproval is the serializable pending-approval record persisted
// in the session store. RecordHash covers every field except RecordHash,
// ChainSeq, and ChainHash (canonical JSON, SHA-256 hex). When a chain
// binder is configured, ChainSeq/ChainHash additionally pin the record to
// its entry in the existing tamper-evident securitylog hash chain
// (internal/securitylog, the chain `reflect verify` checks); no new HMAC
// secret is introduced — the chain's own key stays inside that package.
type PendingApproval struct {
	SchemaVersion  int                   `json:"schema_version"`
	ToolCallID     string                `json:"tool_call_id"`
	ToolName       string                `json:"tool_name"`
	ArgsHash       string                `json:"args_hash"`
	PolicyVersion  string                `json:"policy_version"`
	DecisionInputs DecisionInputs        `json:"decision_inputs"`
	Status         PendingApprovalStatus `json:"status"`
	CreatedAt      time.Time             `json:"created_at"`
	ExpiresAt      *time.Time            `json:"expires_at,omitempty"`
	RecordHash     string                `json:"record_hash"`
	ChainSeq       uint64                `json:"chain_seq,omitempty"`
	ChainHash      string                `json:"chain_hash,omitempty"`
}

// PendingApprovalTTL bounds how long a persisted approval may be honored
// after a restart. It matches the interactive prompt timeout.
const PendingApprovalTTL = 5 * time.Minute

// CanonicalArgsHash hashes tool arguments canonically: JSON with sorted
// object keys (encoding/json sorts map keys), then SHA-256 hex. The hash
// binds an approval to the exact args the user saw; any drift (including
// workspace-argument injection differences) re-prompts.
func CanonicalArgsHash(args map[string]interface{}) string {
	if args == nil {
		args = map[string]interface{}{}
	}
	data, err := json.Marshal(args)
	if err != nil {
		// Unmarshalable args cannot be bound; hash a stable marker so
		// revalidation compares like with like instead of honoring.
		data = []byte(fmt.Sprintf("unmarshalable:%T", args))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PolicyVersion is a fingerprint over the decision inputs that determine
// whether a tool call Asks. It is stable across restarts for the same
// configured policy (no runtime revision counter), and changes when
// autonomy, dry-run, never-allow, or governance presence changes.
func (pe *PermissionEngine) PolicyVersion() string {
	return pe.policyVersion()
}

func (pe *PermissionEngine) policyVersion() string {
	if pe == nil {
		return "nil-engine"
	}
	never := pe.NeverAllow()
	sort.Strings(never)
	payload := fmt.Sprintf("policy-v1\x00autonomy=%s\x00dry_run=%v\x00governance=%v\x00never_allow=%s",
		pe.Autonomy.String(), pe.DryRun, pe.Governance != nil, strings.Join(never, "\x00"))
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func (pe *PermissionEngine) decisionInputs() DecisionInputs {
	if pe == nil {
		return DecisionInputs{}
	}
	never := pe.NeverAllow()
	sort.Strings(never)
	sum := sha256.Sum256([]byte(strings.Join(never, "\x00")))
	return DecisionInputs{
		Autonomy:       pe.Autonomy.String(),
		DryRun:         pe.DryRun,
		NeverAllowHash: hex.EncodeToString(sum[:]),
		Governance:     pe.Governance != nil,
	}
}

// NewPendingApproval builds a pending record for one tool call from the
// engine's current policy fingerprint. ToolCallID may be empty for legacy
// callers without IDs; such records are never honored on resume (there is
// nothing stable to match), only persisted for audit.
func (pe *PermissionEngine) NewPendingApproval(tc ToolCallInfo, now time.Time) PendingApproval {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	expires := now.Add(PendingApprovalTTL)
	rec := PendingApproval{
		SchemaVersion:  PendingApprovalSchemaVersion,
		ToolCallID:     strings.TrimSpace(tc.ID),
		ToolName:       tc.Name,
		ArgsHash:       CanonicalArgsHash(tc.Args),
		PolicyVersion:  pe.policyVersion(),
		DecisionInputs: pe.decisionInputs(),
		Status:         ApprovalStatusPending,
		CreatedAt:      now.UTC(),
		ExpiresAt:      &expires,
	}
	rec.Seal()
	return rec
}

// Seal recomputes RecordHash over the canonical record (excluding the
// hash and chain-binding fields themselves).
func (r *PendingApproval) Seal() {
	r.RecordHash = ""
	r.ChainSeq = 0
	r.ChainHash = ""
	payload, _ := json.Marshal(r)
	sum := sha256.Sum256(payload)
	r.RecordHash = hex.EncodeToString(sum[:])
}

// WithStatus returns a copy of the record in a new status with a fresh
// seal and no chain binding (the binder re-binds on save).
func (r PendingApproval) WithStatus(status PendingApprovalStatus, now time.Time) PendingApproval {
	out := r
	out.Status = status
	// Keep the original expiry: an approval must not gain lifetime by
	// being re-saved. Only a fresh prompt (new record) extends it.
	out.Seal()
	_ = now
	return out
}

// VerifyRecordHash reports whether the stored RecordHash matches the
// canonical record. A false result means the record was altered after
// sealing and must never be honored.
func (r PendingApproval) VerifyRecordHash() bool {
	if r.RecordHash == "" {
		return false
	}
	copyRec := r
	copyRec.RecordHash = ""
	copyRec.ChainSeq = 0
	copyRec.ChainHash = ""
	payload, err := json.Marshal(copyRec)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]) == r.RecordHash
}

// Revalidation verdicts for a persisted approval about to be honored.
type ApprovalVerdict int

const (
	// ApprovalHonor: record is intact, approved, unexpired, and bound to
	// the exact current args + policy version.
	ApprovalHonor ApprovalVerdict = iota
	// ApprovalReprompt: mismatch that a fresh prompt can cure (args
	// changed, policy changed, expired, not yet decided).
	ApprovalReprompt
	// ApprovalRejectIntegrity: the record itself is not trustworthy
	// (tampered hash, unknown schema, chain mismatch). Fail closed:
	// delete the record; do not honor, and do not silently re-prompt as
	// if nothing happened — the caller surfaces the rejection.
	ApprovalRejectIntegrity
)

func (v ApprovalVerdict) String() string {
	switch v {
	case ApprovalHonor:
		return "honor"
	case ApprovalReprompt:
		return "reprompt"
	case ApprovalRejectIntegrity:
		return "reject_integrity"
	default:
		return "unknown"
	}
}

// ErrApprovalIntegrity marks record-integrity failures.
var ErrApprovalIntegrity = errors.New("pending approval integrity failure")

// RevalidatePendingApproval decides whether a persisted record may be
// honored for args under currentPolicyVersion at time now.
func RevalidatePendingApproval(rec PendingApproval, args map[string]interface{}, currentPolicyVersion string, now time.Time) (ApprovalVerdict, string) {
	if rec.SchemaVersion != PendingApprovalSchemaVersion {
		return ApprovalRejectIntegrity, fmt.Sprintf("unsupported pending-approval schema %d", rec.SchemaVersion)
	}
	if !rec.VerifyRecordHash() {
		return ApprovalRejectIntegrity, "pending-approval record hash mismatch (tampered record)"
	}
	if rec.ToolCallID == "" {
		return ApprovalReprompt, "pending approval has no tool call id to match"
	}
	if rec.Status != ApprovalStatusApproved {
		return ApprovalReprompt, fmt.Sprintf("pending approval not approved (status=%s)", rec.Status)
	}
	if rec.ExpiresAt != nil && now.After(*rec.ExpiresAt) {
		return ApprovalReprompt, "pending approval expired"
	}
	if CanonicalArgsHash(args) != rec.ArgsHash {
		return ApprovalReprompt, "tool args changed since approval"
	}
	if currentPolicyVersion != "" && rec.PolicyVersion != currentPolicyVersion {
		return ApprovalReprompt, "policy version changed since approval"
	}
	return ApprovalHonor, ""
}

// ApprovalHookFunc persists lifecycle transitions of a pending approval
// and answers the honor question before a prompt. It is invoked by
// promptDecisionWithSummary:
//
//   - Status=pending, before prompting: persist the pending record. If it
//     returns true, a previously approved persisted record validated and
//     the prompt is skipped (resume path).
//   - Status=approved/rejected, after the prompt resolves: persist the
//     decision (approved records are chain-bound by the store). The
//     return value is ignored.
//
// A nil hook preserves the historical in-process prompt behavior exactly.
type ApprovalHookFunc func(rec PendingApproval) bool
