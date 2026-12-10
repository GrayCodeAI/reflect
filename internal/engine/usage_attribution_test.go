package engine

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

func TestSetUsageAttributionNormalizesWhitespace(t *testing.T) {
	sess := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/m", "", nil, true)
	sess.SetUsageAttribution(UsageAttribution{SubagentID: "  explore\t", MissionID: " m-42 "})
	attrib := sess.usageAttribution()
	if attrib.SubagentID != "explore" || attrib.MissionID != "m-42" {
		t.Fatalf("usageAttribution = %+v, want trimmed identity", attrib)
	}
}

func TestSetUsageAttributionNormalizesQuotaKeys(t *testing.T) {
	sess := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/m", "", nil, true)
	sess.SetUsageAttribution(UsageAttribution{
		QuotaProjectKey: "  /repo/project\t",
		WorktreePath:    " /tmp/reflect-wt-1 ",
	})
	attrib := sess.usageAttribution()
	if attrib.QuotaProjectKey != "/repo/project" || attrib.WorktreePath != "/tmp/reflect-wt-1" {
		t.Fatalf("usageAttribution = %+v, want trimmed quota key/worktree", attrib)
	}
}

func TestCanonicalQuotaProjectKey(t *testing.T) {
	if got := CanonicalQuotaProjectKey(""); got != "" {
		t.Errorf("CanonicalQuotaProjectKey(\"\") = %q, want empty", got)
	}
	if got := CanonicalQuotaProjectKey("   "); got != "" {
		t.Errorf("whitespace-only key = %q, want empty", got)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if got, want := CanonicalQuotaProjectKey(repo+"/"), repo; got != want {
		t.Errorf("trailing-slash key = %q, want %q (cleaned)", got, want)
	}
	if got, want := CanonicalQuotaProjectKey(filepath.Join(repo, "sub", "..")), repo; got != want {
		t.Errorf("dotdot key = %q, want %q (cleaned)", got, want)
	}
	wantRel, _ := filepath.Abs(filepath.Join("some", "repo"))
	if got := CanonicalQuotaProjectKey("some/repo"); got != wantRel {
		t.Errorf("relative key = %q, want absolute %q", got, wantRel)
	}
	if got := CanonicalQuotaProjectKey("  " + repo + "  "); got != repo {
		t.Errorf("padded key = %q, want %q (trimmed)", got, repo)
	}
}

func TestSubSessionInheritsMissionAttribution(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	parent := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/m", "", tool.NewRegistry(), true)
	parent.SetUsageAttribution(UsageAttribution{SubagentID: "worker:feat-1", MissionID: "m-42"})

	sub := parent.SubSession("acme/m", "", nil)
	attrib := sub.usageAttribution()
	if attrib.MissionID != "m-42" {
		t.Errorf("child MissionID = %q, want inherited m-42", attrib.MissionID)
	}
	if attrib.SubagentID != "" {
		t.Errorf("child SubagentID = %q, want cleared (set by the spawn site)", attrib.SubagentID)
	}
}

func TestRecordStreamUsageStampsAttribution(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	sess := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/attr-model", "", nil, true)
	sess.SetUsageAttribution(UsageAttribution{SubagentID: "explore", MissionID: "m-42"})
	ch := make(chan StreamEvent, 1)

	sess.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: 10, CompletionTokens: 5}, "acme", "acme/attr-model", "tool", time.Now(), false)
	<-ch

	records, err := usage.Read()
	if err != nil {
		t.Fatalf("usage.Read: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("ledger has %d records, want 1", len(records))
	}
	r := records[0]
	if r.Model != "acme/attr-model" {
		t.Errorf("record model = %q, want acme/attr-model", r.Model)
	}
	if r.TaskType != "tool" {
		t.Errorf("record TaskType = %q, want tool", r.TaskType)
	}
	if r.SubagentID != "explore" || r.MissionID != "m-42" {
		t.Errorf("record attribution = %q/%q, want explore/m-42", r.SubagentID, r.MissionID)
	}
}

func TestRecordStreamUsageMainSessionOmitsAttribution(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	sess := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/main-model", "", nil, true)
	ch := make(chan StreamEvent, 1)

	sess.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: 10, CompletionTokens: 5}, "acme", "acme/main-model", "code", time.Now(), false)
	<-ch

	records, err := usage.Read()
	if err != nil {
		t.Fatalf("usage.Read: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("ledger has %d records, want 1", len(records))
	}
	r := records[0]
	if r.SubagentID != "" || r.MissionID != "" {
		t.Errorf("main-session record gained attribution: %+v", r)
	}
	if r.TaskType != "code" {
		t.Errorf("record TaskType = %q, want code", r.TaskType)
	}
	if r.ProjectKey != "" || r.WorktreePath != "" {
		t.Errorf("main-session record gained quota attribution: %+v", r)
	}
}

// drainRecordEvents consumes and closes a recordStreamUsage channel.
func drainRecordEvents(ch chan StreamEvent) {
	close(ch)
	for range ch {
	}
}

func TestSubSessionInheritsQuotaAttribution(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	parent := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/m", "", tool.NewRegistry(), true)
	repo := filepath.Join(t.TempDir(), "repo")
	parent.SetUsageAttribution(UsageAttribution{
		SubagentID:      "worker:feat-1",
		MissionID:       "m-42",
		QuotaProjectKey: CanonicalQuotaProjectKey(repo),
		WorktreePath:    "/tmp/reflect-wt-1",
	})

	sub := parent.SubSession("acme/m", "", nil)
	attrib := sub.usageAttribution()
	if attrib.MissionID != "m-42" {
		t.Errorf("child MissionID = %q, want inherited m-42", attrib.MissionID)
	}
	if attrib.QuotaProjectKey != CanonicalQuotaProjectKey(repo) {
		t.Errorf("child QuotaProjectKey = %q, want inherited canonical repo", attrib.QuotaProjectKey)
	}
	if attrib.WorktreePath != "/tmp/reflect-wt-1" {
		t.Errorf("child WorktreePath = %q, want inherited parent worktree", attrib.WorktreePath)
	}
	if attrib.SubagentID != "" {
		t.Errorf("child SubagentID = %q, want cleared (set by the spawn site)", attrib.SubagentID)
	}
}

// TestWorkerQuotaChargesCanonicalProjectNotWorktree is the mission-worker
// fixture: two worker sessions running in different ephemeral worktrees
// (different WorkingDir) charge the same canonical project key, so the
// project counter aggregates both and no per-worktree counter is created.
// The worktree survives only as secondary ledger metadata; per-feature
// attribution remains in the agent quota scope.
func TestWorkerQuotaChargesCanonicalProjectNotWorktree(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	wt1 := filepath.Join(dir, "wt-feat-1")
	wt2 := filepath.Join(dir, "wt-feat-2")
	quotaPath := filepath.Join(dir, "usage_quotas.json")
	canonical := CanonicalQuotaProjectKey(repo)

	recordFromWorker := func(workDir, subagentID string, promptTokens int) {
		t.Helper()
		sess := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/worker-model", "", tool.NewRegistry(), true)
		sess.Tools().SetWorkingDir(workDir)
		if err := sess.SetUsageLimits(UsageLimits{
			ProjectTokenQuota: 1000,
			AgentTokenQuota:   10000,
			QuotaPath:         quotaPath,
		}); err != nil {
			t.Fatalf("SetUsageLimits: %v", err)
		}
		sess.SetUsageAttribution(UsageAttribution{
			SubagentID:      subagentID,
			MissionID:       "m-42",
			QuotaProjectKey: canonical,
			WorktreePath:    workDir,
		})
		ch := make(chan StreamEvent, 16)
		sess.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: promptTokens, CompletionTokens: 0}, "acme", "acme/worker-model", "tool", time.Now(), false)
		drainRecordEvents(ch)
	}

	recordFromWorker(wt1, "worker:feat-1", 400)
	recordFromWorker(wt2, "worker:feat-2", 250)

	store := NewQuotaStore(quotaPath, QuotaLimits{ProjectTokens: 1000, AgentTokens: 10000})
	c, ok := store.Counter("project", canonical)
	if !ok || c.Tokens != 650 || c.Requests != 2 {
		t.Fatalf("canonical project counter = %+v ok=%v, want 650 tokens / 2 requests aggregated across worktrees", c, ok)
	}
	for _, wt := range []string{wt1, wt2} {
		if wc, wok := store.Counter("project", wt); wok {
			t.Errorf("per-worktree project counter exists for %q: %+v (spend must not fragment by worktree)", wt, wc)
		}
	}
	// Per-feature attribution is preserved in the agent scope.
	if ac, aok := store.Counter("agent", "worker:feat-1"); !aok || ac.Tokens != 400 {
		t.Errorf("agent counter worker:feat-1 = %+v ok=%v, want 400 tokens", ac, aok)
	}
	if ac, aok := store.Counter("agent", "worker:feat-2"); !aok || ac.Tokens != 250 {
		t.Errorf("agent counter worker:feat-2 = %+v ok=%v, want 250 tokens", ac, aok)
	}

	// Ledger records carry the canonical key plus the worktree as
	// secondary metadata, exactly once per generation.
	records, err := usage.Read()
	if err != nil {
		t.Fatalf("usage.Read: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("ledger has %d records, want 2 (one per worker generation, no double count)", len(records))
	}
	bySubagent := map[string]usage.Record{}
	for _, r := range records {
		bySubagent[r.SubagentID] = r
		if r.ProjectKey != canonical || r.MissionID != "m-42" {
			t.Errorf("worker record attribution = project=%q mission=%q, want %q/m-42", r.ProjectKey, r.MissionID, canonical)
		}
	}
	if r := bySubagent["worker:feat-1"]; r.WorktreePath != wt1 {
		t.Errorf("feat-1 record worktree = %q, want %q (secondary metadata)", r.WorktreePath, wt1)
	}
	if r := bySubagent["worker:feat-2"]; r.WorktreePath != wt2 {
		t.Errorf("feat-2 record worktree = %q, want %q (secondary metadata)", r.WorktreePath, wt2)
	}
}

// TestNonMissionQuotaStillKeysByWorkingDir pins the untouched fallback:
// a session with no quota attribution (the main interactive session)
// still charges its WorkingDir(), and its ledger record gains no quota
// metadata.
func TestNonMissionQuotaStillKeysByWorkingDir(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	quotaPath := filepath.Join(dir, "usage_quotas.json")

	sess := NewSessionWithClient(NewMockClientForTest(), "acme", "acme/main-model", "", tool.NewRegistry(), true)
	sess.Tools().SetWorkingDir(repo)
	if err := sess.SetUsageLimits(UsageLimits{
		ProjectTokenQuota: 1000,
		QuotaPath:         quotaPath,
	}); err != nil {
		t.Fatalf("SetUsageLimits: %v", err)
	}
	ch := make(chan StreamEvent, 16)
	sess.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: 100, CompletionTokens: 0}, "acme", "acme/main-model", "code", time.Now(), false)
	drainRecordEvents(ch)

	store := NewQuotaStore(quotaPath, QuotaLimits{ProjectTokens: 1000})
	c, ok := store.Counter("project", repo)
	if !ok || c.Tokens != 100 {
		t.Fatalf("non-mission project counter keyed by WorkingDir = %+v ok=%v, want 100 tokens", c, ok)
	}
	records, err := usage.Read()
	if err != nil {
		t.Fatalf("usage.Read: %v", err)
	}
	if len(records) != 1 || records[0].ProjectKey != "" || records[0].WorktreePath != "" {
		t.Fatalf("main-session ledger records = %+v, want 1 record with no quota metadata", records)
	}
}
