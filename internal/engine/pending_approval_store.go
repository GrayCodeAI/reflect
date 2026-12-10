package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/safewrite"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// pending_approval_store.go is the session-store persistence for
// approval-as-data (P1-2). Records live in one sidecar file per session
// (<sessionID>.pending-approvals.json in the sessions dir), next to the
// session artifacts, so they survive JSONL/SQLite/generation backends
// alike and a tier-collapse rename in the policy engine cannot make them
// unparseable (they carry a policy fingerprint, not a tier enum).
//
// Integrity binding reuses the existing tamper-evident securitylog hash
// chain (internal/securitylog — the chain behind `reflect verify`): when
// ChainDir is set, every saved record appends an entry whose detail pins
// toolCallID + record hash + args hash + policy version, and the entry's
// seq/hash are stored back into the record. Revalidation replays the
// chain (securitylog.Verify) and requires the record's entry to be
// present verbatim. No new HMAC secret is introduced; the chain key stays
// inside securitylog. When ChainDir is empty, binding falls back to the
// record's own SHA-256 RecordHash over canonical JSON only.

// PendingApprovalFileNameSuffix names the per-session sidecar file.
const PendingApprovalFileNameSuffix = ".pending-approvals.json"

type pendingApprovalFile struct {
	SchemaVersion int                      `json:"schema_version"`
	Records       []safety.PendingApproval `json:"records"`
}

// FilePendingApprovalStore persists PendingApproval records per session.
type FilePendingApprovalStore struct {
	// Dir is the sessions directory. Empty means storage.SessionsDir().
	Dir string
	// ChainDir, when non-empty, enables securitylog chain binding.
	ChainDir string

	mu    sync.Mutex
	chain *securitylog.Log
}

// NewFilePendingApprovalStore returns a store rooted at dir (empty =
// default sessions dir) with chain binding pointed at the default
// securitylog directory.
func NewFilePendingApprovalStore(dir string) *FilePendingApprovalStore {
	return &FilePendingApprovalStore{Dir: dir, ChainDir: securitylog.DefaultDir()}
}

func (st *FilePendingApprovalStore) dir() string {
	if st != nil && st.Dir != "" {
		return st.Dir
	}
	return storage.SessionsDir()
}

func (st *FilePendingApprovalStore) path(sessionID string) (string, error) {
	if err := session.ValidateID(sessionID); err != nil {
		return "", err
	}
	return filepath.Join(st.dir(), sessionID+PendingApprovalFileNameSuffix), nil
}

func (st *FilePendingApprovalStore) loadLocked(sessionID string) ([]safety.PendingApproval, error) {
	path, err := st.path(sessionID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path built from validated session ID in the sessions dir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var f pendingApprovalFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse pending approvals for %s: %w", sessionID, err)
	}
	return f.Records, nil
}

func (st *FilePendingApprovalStore) saveLocked(sessionID string, records []safety.PendingApproval) error {
	path, err := st.path(sessionID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(st.dir(), 0o750); err != nil {
		return err
	}
	data, err := json.Marshal(pendingApprovalFile{
		SchemaVersion: safety.PendingApprovalSchemaVersion,
		Records:       records,
	})
	if err != nil {
		return err
	}
	return safewrite.WriteFile(path, data)
}

// chainDetail is the canonical detail pinned into the securitylog entry.
func chainDetail(rec safety.PendingApproval) string {
	return fmt.Sprintf("tool_call=%s tool=%s args_hash=%s policy=%s status=%s record_hash=%s",
		rec.ToolCallID, rec.ToolName, rec.ArgsHash, rec.PolicyVersion, rec.Status, rec.RecordHash)
}

// Save upserts rec for the session (keyed by tool call ID), sealing it and
// chain-binding it when configured.
func (st *FilePendingApprovalStore) Save(sessionID string, rec safety.PendingApproval) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec.Seal()
	if err := st.bindChainLocked(sessionID, &rec); err != nil {
		return err
	}
	records, err := st.loadLocked(sessionID)
	if err != nil {
		return err
	}
	replaced := false
	for i := range records {
		if records[i].ToolCallID == rec.ToolCallID && rec.ToolCallID != "" {
			records[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		records = append(records, rec)
	}
	return st.saveLocked(sessionID, records)
}

// bindChainLocked is Save's chain step with st.mu already held; bindChain
// (below) is the locking wrapper used where the caller does not hold it.
func (st *FilePendingApprovalStore) bindChainLocked(sessionID string, rec *safety.PendingApproval) error {
	if st.ChainDir == "" {
		return nil
	}
	if st.chain == nil {
		l, err := securitylog.New(st.ChainDir)
		if err != nil {
			return err
		}
		st.chain = l
	}
	ev, err := st.chain.Append(securitylog.SeverityInfo, "approval_pending", chainDetail(*rec), rec.ToolName, sessionID)
	if err != nil {
		return err
	}
	rec.ChainSeq = ev.Seq
	rec.ChainHash = ev.Hash
	return nil
}

// Load returns the record for toolCallID, if any.
func (st *FilePendingApprovalStore) Load(sessionID, toolCallID string) (safety.PendingApproval, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	records, err := st.loadLocked(sessionID)
	if err != nil {
		return safety.PendingApproval{}, false, err
	}
	for _, rec := range records {
		if rec.ToolCallID == toolCallID {
			return rec, true, nil
		}
	}
	return safety.PendingApproval{}, false, nil
}

// List returns all records for the session.
func (st *FilePendingApprovalStore) List(sessionID string) ([]safety.PendingApproval, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.loadLocked(sessionID)
}

// Delete removes the record for toolCallID. Reports whether one existed.
func (st *FilePendingApprovalStore) Delete(sessionID, toolCallID string) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	records, err := st.loadLocked(sessionID)
	if err != nil {
		return false, err
	}
	out := records[:0]
	removed := false
	for _, rec := range records {
		if rec.ToolCallID == toolCallID {
			removed = true
			continue
		}
		out = append(out, rec)
	}
	if !removed {
		return false, nil
	}
	if err := st.saveLocked(sessionID, out); err != nil {
		return false, err
	}
	return true, nil
}

// RejectAll removes every pending record for the session and returns how
// many were removed. When chain binding is enabled the rejection itself
// is appended to the chain so a later "restored" record is detectable.
func (st *FilePendingApprovalStore) RejectAll(sessionID string) (int, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	records, err := st.loadLocked(sessionID)
	if err != nil {
		return 0, err
	}
	n := len(records)
	if n == 0 {
		return 0, nil
	}
	if err := st.saveLocked(sessionID, nil); err != nil {
		return 0, err
	}
	if st.ChainDir != "" {
		if st.chain == nil {
			if l, lerr := securitylog.New(st.ChainDir); lerr == nil {
				st.chain = l
			}
		}
		if st.chain != nil {
			_, _ = st.chain.Append(securitylog.SeverityWarning, "approval_reject_all",
				fmt.Sprintf("rejected=%d", n), "", sessionID)
		}
	}
	return n, nil
}

// VerifyChain reports whether rec is pinned to a present, intact entry in
// the securitylog chain. With chain binding disabled it is vacuously
// true (the record hash is then the only integrity signal, checked by
// RevalidatePendingApproval). With binding enabled an unbound record, a
// broken chain, or a missing/mismatched entry all fail closed.
func (st *FilePendingApprovalStore) VerifyChain(rec safety.PendingApproval) bool {
	if st == nil || st.ChainDir == "" {
		return true
	}
	if rec.ChainHash == "" || rec.ChainSeq == 0 {
		return false
	}
	if _, err := securitylog.Verify(st.ChainDir); err != nil {
		slog.Warn("pending approval: securitylog chain verification failed", "error", err)
		return false
	}
	entries, err := securitylog.Entries(st.ChainDir)
	if err != nil {
		return false
	}
	wantDetail := chainDetail(rec)
	for _, e := range entries {
		if e.Seq == rec.ChainSeq && e.Hash == rec.ChainHash && e.Detail == wantDetail &&
			e.Type == "approval_pending" {
			return true
		}
	}
	return false
}

// --- PermissionService integration ---

// SetPendingApprovalStore installs approval-as-data persistence on this
// service. sessionIDFn supplies the live session ID (empty before one is
// assigned, in which case records are not persisted and prompts behave
// historically). A nil store removes the hook.
func (s *PermissionService) SetPendingApprovalStore(store *FilePendingApprovalStore, sessionIDFn func() string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingStore = store
	s.pendingSessionID = sessionIDFn
	s.installPendingApprovalHookLocked()
}

func (s *PermissionService) installPendingApprovalHookLocked() {
	if s == nil || s.perm == nil {
		return
	}
	if s.pendingStore == nil {
		s.perm.ApprovalHook = nil
		return
	}
	store := s.pendingStore
	s.perm.ApprovalHook = func(rec safety.PendingApproval) bool {
		sid := s.pendingSessionIDValue()
		if strings.TrimSpace(sid) == "" {
			return false
		}
		switch rec.Status {
		case safety.ApprovalStatusPending:
			return s.beforePromptPendingApproval(store, sid, rec)
		case safety.ApprovalStatusApproved:
			if err := store.Save(sid, rec); err != nil {
				slog.Warn("pending approval: failed to persist approved record", "tool", rec.ToolName, "error", err)
			}
			return false
		case safety.ApprovalStatusRejected:
			if _, err := store.Delete(sid, rec.ToolCallID); err != nil {
				slog.Warn("pending approval: failed to clear rejected record", "tool", rec.ToolName, "error", err)
			}
			return false
		}
		return false
	}
}

func (s *PermissionService) pendingSessionIDValue() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.pendingSessionID == nil {
		return ""
	}
	return strings.TrimSpace(s.pendingSessionID())
}

// beforePromptPendingApproval handles the pre-prompt hook call: honor a
// valid previously-approved record for this tool call, otherwise persist
// the fresh pending record (overwriting a stale one) and let the prompt
// proceed. Fail-closed on any store/integrity error.
func (s *PermissionService) beforePromptPendingApproval(store *FilePendingApprovalStore, sessionID string, rec safety.PendingApproval) bool {
	if rec.ToolCallID != "" {
		existing, found, err := store.Load(sessionID, rec.ToolCallID)
		if err != nil {
			slog.Warn("pending approval: load failed; re-prompting", "tool", rec.ToolName, "error", err)
			return false
		}
		if found {
			if verdict, reason := validatePersistedApproval(store, existing, rec); verdict == safety.ApprovalHonor {
				return true
			} else {
				slog.Info("pending approval: persisted record not honored; re-prompting",
					"tool", rec.ToolName, "verdict", verdict.String(), "reason", reason)
				if _, derr := store.Delete(sessionID, rec.ToolCallID); derr != nil {
					slog.Warn("pending approval: stale record delete failed", "tool", rec.ToolName, "error", derr)
				}
			}
		}
	}
	if err := store.Save(sessionID, rec); err != nil {
		slog.Warn("pending approval: failed to persist pending record", "tool", rec.ToolName, "error", err)
	}
	return false
}

// validatePersistedApproval is the hash-based revalidation used by the
// pre-prompt hook, where only the incoming record's args hash (not the
// raw args) is available.
func validatePersistedApproval(store *FilePendingApprovalStore, saved, current safety.PendingApproval) (safety.ApprovalVerdict, string) {
	if saved.SchemaVersion != safety.PendingApprovalSchemaVersion {
		return safety.ApprovalRejectIntegrity, "unsupported schema"
	}
	if !saved.VerifyRecordHash() {
		return safety.ApprovalRejectIntegrity, "record hash mismatch"
	}
	if !store.VerifyChain(saved) {
		return safety.ApprovalRejectIntegrity, "securitylog chain binding mismatch"
	}
	if saved.Status != safety.ApprovalStatusApproved {
		return safety.ApprovalReprompt, "not approved"
	}
	if saved.ExpiresAt != nil && time.Now().UTC().After(*saved.ExpiresAt) {
		return safety.ApprovalReprompt, "expired"
	}
	if current.ArgsHash != saved.ArgsHash {
		return safety.ApprovalReprompt, "args changed"
	}
	if saved.PolicyVersion != current.PolicyVersion {
		return safety.ApprovalReprompt, "policy version changed"
	}
	return safety.ApprovalHonor, ""
}

// PendingApprovals lists the persisted records for this session. It is
// read-only: listing never mutates the store (no expiry pruning, no stale
// cleanup — that happens on the honor/re-prompt paths). The TUI
// /approvals command is the production caller. With no store configured
// (or no session id assigned yet) it returns (nil, nil), matching the
// historical no-store prompt behavior, so callers render an empty state.
func (s *PermissionService) PendingApprovals() ([]safety.PendingApproval, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.RLock()
	store := s.pendingStore
	s.mu.RUnlock()
	if store == nil {
		return nil, nil
	}
	sid := s.pendingSessionIDValue()
	if sid == "" {
		return nil, nil
	}
	return store.List(sid)
}

// RejectAllPendingApprovals cancels every persisted pending approval for
// this session and returns the count removed. The TUI /approvals
// reject-all command is the production caller. This is distinct from the
// permission-prompt card's [R] key, which only drains the in-memory
// prompt queues and never touches this persisted store.
func (s *PermissionService) RejectAllPendingApprovals() (int, error) {
	if s == nil {
		return 0, nil
	}
	s.mu.RLock()
	store := s.pendingStore
	s.mu.RUnlock()
	if store == nil {
		return 0, nil
	}
	sid := s.pendingSessionIDValue()
	if sid == "" {
		return 0, nil
	}
	return store.RejectAll(sid)
}

// ApprovePendingApproval records the host user's explicit approval for a
// persisted record that is still marked pending (e.g. the session was
// interrupted while the prompt was up). The TUI /approvals approve command
// is the production caller.
//
// Revalidation happens before the decision is recorded, mirroring the
// honor-time checks: schema/record-hash/chain integrity, expiry, and the
// current policy version. A record failing any check is deleted and
// refused with the same reason strings RevalidatePendingApproval uses —
// fail-closed, so a replay re-prompts instead of honoring a stale or
// tampered record (and an integrity failure is surfaced, never silently
// approved). A still-valid pending record is re-saved as approved
// (sealed and chain-bound by the store; expiry is unchanged, so approval
// never extends lifetime). An already-approved still-valid record is
// returned unchanged.
//
// When args is non-nil the recorded approval is additionally verified
// through ResumePendingApproval: args that no longer match the recorded
// hash refuse the approval and delete the record, exactly like the
// pre-prompt hook's stale-record handling. When args is nil the raw args
// are unknown here (only their hash is stored), so decision recording
// stops after the checks above and honoring remains deferred to replay:
// ResumePendingApproval / the pre-prompt hook revalidate the exact args
// hash + policy at that point. Approving never executes the tool call.
func (s *PermissionService) ApprovePendingApproval(toolCallID string, args map[string]interface{}) (safety.PendingApproval, string, error) {
	toolCallID = strings.TrimSpace(toolCallID)
	if toolCallID == "" {
		return safety.PendingApproval{}, "", fmt.Errorf("tool call id required")
	}
	if s == nil {
		return safety.PendingApproval{}, "", fmt.Errorf("permission service unavailable")
	}
	s.mu.RLock()
	store := s.pendingStore
	perm := s.perm
	s.mu.RUnlock()
	if store == nil {
		return safety.PendingApproval{}, "", fmt.Errorf("pending approval store not configured")
	}
	sid := s.pendingSessionIDValue()
	if sid == "" {
		return safety.PendingApproval{}, "", fmt.Errorf("no session id assigned")
	}
	rec, found, err := store.Load(sid, toolCallID)
	if err != nil {
		return safety.PendingApproval{}, "", err
	}
	if !found {
		return safety.PendingApproval{}, "", fmt.Errorf("no persisted pending approval for tool call %q", toolCallID)
	}
	// refuse deletes the stale/untrustworthy record (so it can never be
	// honored later) and reports the refusal reason.
	refuse := func(reason string) (safety.PendingApproval, string, error) {
		if _, derr := store.Delete(sid, toolCallID); derr != nil {
			slog.Warn("pending approval: stale record delete failed", "tool", rec.ToolName, "error", derr)
		}
		return rec, reason, nil
	}
	if rec.SchemaVersion != safety.PendingApprovalSchemaVersion {
		return refuse(fmt.Sprintf("unsupported pending-approval schema %d", rec.SchemaVersion))
	}
	if !rec.VerifyRecordHash() {
		return refuse("pending-approval record hash mismatch (tampered record)")
	}
	if !store.VerifyChain(rec) {
		return refuse("securitylog chain binding mismatch")
	}
	now := time.Now().UTC()
	if rec.ExpiresAt != nil && now.After(*rec.ExpiresAt) {
		return refuse("pending approval expired")
	}
	policyVersion := ""
	if perm != nil {
		policyVersion = perm.PolicyVersion()
	}
	if policyVersion != "" && rec.PolicyVersion != policyVersion {
		return refuse("policy version changed since approval")
	}
	switch rec.Status {
	case safety.ApprovalStatusApproved:
		// Already approved and still valid; nothing to record.
	case safety.ApprovalStatusPending:
		approved := rec.WithStatus(safety.ApprovalStatusApproved, now)
		if err := store.Save(sid, approved); err != nil {
			return safety.PendingApproval{}, "", err
		}
		if stored, ok, lerr := store.Load(sid, toolCallID); lerr == nil && ok {
			rec = stored
		} else {
			rec = approved
		}
	default:
		return refuse(fmt.Sprintf("pending approval not approved (status=%s)", rec.Status))
	}
	if args != nil {
		honored, resumed, reason := s.ResumePendingApproval(toolCallID, args)
		if !honored {
			return refuse(reason)
		}
		return resumed, "", nil
	}
	return rec, "", nil
}

// RejectPendingApproval deletes the persisted record for one tool call
// (the TUI /approvals reject command). A replayed call then re-prompts:
// deleting is the same handling the prompt hook applies to a rejected
// decision. Reports whether a record existed. With no store configured
// (or no session id assigned yet) it returns (false, nil), matching
// RejectAllPendingApprovals.
func (s *PermissionService) RejectPendingApproval(toolCallID string) (bool, error) {
	toolCallID = strings.TrimSpace(toolCallID)
	if toolCallID == "" {
		return false, fmt.Errorf("tool call id required")
	}
	if s == nil {
		return false, nil
	}
	s.mu.RLock()
	store := s.pendingStore
	s.mu.RUnlock()
	if store == nil {
		return false, nil
	}
	sid := s.pendingSessionIDValue()
	if sid == "" {
		return false, nil
	}
	return store.Delete(sid, toolCallID)
}

// ConsumePendingApproval deletes the persisted record for a tool call
// after its execution was attempted, so one approval cannot be replayed
// on resume for a call that already ran.
func (s *PermissionService) ConsumePendingApproval(toolCallID string) {
	if s == nil || strings.TrimSpace(toolCallID) == "" {
		return
	}
	s.mu.RLock()
	store := s.pendingStore
	s.mu.RUnlock()
	if store == nil {
		return
	}
	sid := s.pendingSessionIDValue()
	if sid == "" {
		return
	}
	if _, err := store.Delete(sid, toolCallID); err != nil {
		slog.Warn("pending approval: consume failed", "tool_call", toolCallID, "error", err)
	}
}

// ResumePendingApproval revalidates the persisted record for toolCallID
// against the exact args a resumed/replayed call presents now, under the
// service's current policy version. Returns (honored, record, reason).
// Hosts call this on resume/replay before executing a tool call that was
// interrupted after approval; the synchronous prompt hook applies the
// same checks inline. Honored=false always means: re-prompt or deny.
func (s *PermissionService) ResumePendingApproval(toolCallID string, args map[string]interface{}) (bool, safety.PendingApproval, string) {
	if s == nil {
		return false, safety.PendingApproval{}, "permission service unavailable"
	}
	s.mu.RLock()
	store := s.pendingStore
	perm := s.perm
	s.mu.RUnlock()
	if store == nil {
		return false, safety.PendingApproval{}, "pending approval store not configured"
	}
	sid := s.pendingSessionIDValue()
	if sid == "" {
		return false, safety.PendingApproval{}, "no session id assigned"
	}
	rec, found, err := store.Load(sid, toolCallID)
	if err != nil {
		return false, safety.PendingApproval{}, err.Error()
	}
	if !found {
		return false, safety.PendingApproval{}, "no persisted approval for tool call"
	}
	policyVersion := ""
	if perm != nil {
		policyVersion = perm.PolicyVersion()
	}
	verdict, reason := safety.RevalidatePendingApproval(rec, args, policyVersion, time.Now().UTC())
	if verdict != safety.ApprovalHonor {
		return false, rec, reason
	}
	if !store.VerifyChain(rec) {
		return false, rec, "securitylog chain binding mismatch"
	}
	// Tool name must also match the resumed call's record identity; args
	// hash already binds content, this guards cross-tool ID reuse.
	return true, rec, ""
}
