package mission

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func fakeWorkerSessionFactory() WorkerSessionFactory {
	return func(_ context.Context, provider, model, prompt string, allowed []tool.Tool) (*engine.Session, error) {
		return engine.NewSessionWithClient(engine.NewMockClientForTest(), provider, model, prompt, tool.NewRegistry(allowed...), false), nil
	}
}

// The canonical quota key is the source repo (RepoDir), never the
// ephemeral worktree; the worktree travels as secondary metadata.
func TestWorkerUsageAttributionUsesCanonicalRepoKey(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	wt := filepath.Join(dir, "wt-feat-1")

	cfg := Config{RepoDir: repo, MissionID: "m-9"}
	attrib := workerUsageAttribution(cfg, "worker:feat-1", wt)
	if attrib.QuotaProjectKey != engine.CanonicalQuotaProjectKey(repo) {
		t.Fatalf("QuotaProjectKey = %q, want canonical repo %q", attrib.QuotaProjectKey, engine.CanonicalQuotaProjectKey(repo))
	}
	if attrib.WorktreePath != wt {
		t.Fatalf("WorktreePath = %q, want worker worktree %q as secondary metadata", attrib.WorktreePath, wt)
	}
	if attrib.SubagentID != "worker:feat-1" || attrib.MissionID != "m-9" {
		t.Fatalf("attribution = %+v, want worker:feat-1/m-9", attrib)
	}
	if strings.Contains(attrib.QuotaProjectKey, "wt-") {
		t.Fatalf("quota key %q must not be the ephemeral worktree", attrib.QuotaProjectKey)
	}

	// An unclean RepoDir canonicalises to the same key.
	unclean := Config{RepoDir: repo + "/", MissionID: "m-9"}
	if got := workerUsageAttribution(unclean, "worker:feat-1", wt).QuotaProjectKey; got != engine.CanonicalQuotaProjectKey(repo) {
		t.Fatalf("unclean RepoDir key = %q, want %q", got, engine.CanonicalQuotaProjectKey(repo))
	}

	// Explicit override wins over RepoDir.
	overrideRepo := filepath.Join(dir, "override-repo")
	overridden := Config{RepoDir: repo, QuotaProjectKey: overrideRepo, MissionID: "m-9"}
	if got := workerUsageAttribution(overridden, "validator:feat-1", wt).QuotaProjectKey; got != engine.CanonicalQuotaProjectKey(overrideRepo) {
		t.Fatalf("override key = %q, want %q", got, engine.CanonicalQuotaProjectKey(overrideRepo))
	}

	// No repo and no override: empty key, so sessions keep the legacy
	// WorkingDir() fallback.
	legacy := workerUsageAttribution(Config{MissionID: "m-9"}, "worker:feat-1", wt)
	if legacy.QuotaProjectKey != "" {
		t.Fatalf("legacy QuotaProjectKey = %q, want empty", legacy.QuotaProjectKey)
	}
}

// newWorkerSession installs both the hard axes (unchanged) and the quota
// axes/window/path onto the worker session's UsageLimits.
func TestNewWorkerSessionInstallsQuotaLimits(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	wt := filepath.Join(dir, "wt-feat-1")
	quotaPath := filepath.Join(dir, "usage_quotas.json")

	cfg := Config{
		RepoDir:                      repo,
		SessionFactory:               fakeWorkerSessionFactory(),
		PerWorkerMaxSteps:            9,
		PerWorkerTokenBudget:         4000,
		PerWorkerProjectTokenQuota:   5000,
		PerWorkerProjectCostQuotaUSD: 12.5,
		PerWorkerAgentTokenQuota:     500,
		PerWorkerAgentCostQuotaUSD:   1.5,
		PerWorkerQuotaWindow:         time.Hour,
		QuotaPath:                    quotaPath,
	}
	sess, err := cfg.newWorkerSession(context.Background(), "test", "test-model", "prompt", wt, nil)
	if err != nil {
		t.Fatalf("newWorkerSession: %v", err)
	}
	if sess.WorkingDir() != wt {
		t.Fatalf("worker WorkingDir = %q, want its worktree %q (execution dir unchanged)", sess.WorkingDir(), wt)
	}
	budget := sess.UsageBudget()
	if budget == nil {
		t.Fatal("hard per-worker axes must still install a usage budget")
	}
	limits := budget.Limits()
	want := engine.UsageLimits{
		MaxSteps:            9,
		TokenBudget:         4000,
		ProjectTokenQuota:   5000,
		ProjectCostQuotaUSD: 12.5,
		AgentTokenQuota:     500,
		AgentCostQuotaUSD:   1.5,
		QuotaWindow:         time.Hour,
		QuotaPath:           quotaPath,
	}
	if limits != want {
		t.Fatalf("installed limits = %+v, want %+v", limits, want)
	}
}

// A quota-only mission config installs no hard budget but must still
// install the quota store: a streamed worker generation (mock client,
// 15 tokens) charges the canonical repo counter in the configured file
// and creates no per-worktree counter.
func TestWorkerSessionQuotaOnlyChargesCanonicalProject(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	wt := filepath.Join(dir, "wt-feat-1")
	quotaPath := filepath.Join(dir, "usage_quotas.json")

	cfg := Config{
		RepoDir:                    repo,
		MissionID:                  "m-9",
		SessionFactory:             fakeWorkerSessionFactory(),
		PerWorkerProjectTokenQuota: 1000,
		PerWorkerAgentTokenQuota:   10000,
		QuotaPath:                  quotaPath,
	}
	sess, err := cfg.newWorkerSession(context.Background(), "test", "test-model", "prompt", wt, nil)
	if err != nil {
		t.Fatalf("newWorkerSession: %v", err)
	}
	if sess.UsageBudget() != nil {
		t.Fatal("quota-only config must not install a hard usage budget")
	}
	sess.SetUsageAttribution(workerUsageAttribution(cfg, "worker:feat-1", wt))
	sess.AddUser("implement the feature")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events, err := sess.Stream(ctx)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range events {
	}

	store := engine.NewQuotaStore(quotaPath, engine.QuotaLimits{ProjectTokens: 1000, AgentTokens: 10000})
	c, ok := store.Counter("project", engine.CanonicalQuotaProjectKey(repo))
	if !ok {
		t.Fatalf("no canonical project counter in %s (quota-only worker session must install the store)", quotaPath)
	}
	if c.Tokens != 15 || c.Requests != 1 {
		t.Fatalf("canonical project counter = %+v, want the mock generation's 15 tokens / 1 request", c)
	}
	if _, wok := store.Counter("project", wt); wok {
		t.Fatalf("per-worktree project counter created for %q; spend must charge the canonical repo", wt)
	}
	if ac, aok := store.Counter("agent", "worker:feat-1"); !aok || ac.Tokens != 15 {
		t.Fatalf("agent counter = %+v ok=%v, want 15 tokens for worker:feat-1", ac, aok)
	}
}

// Zero quota config (and a window alone) installs nothing, preserving
// the pre-change worker behaviour.
func TestNewWorkerSessionWithoutQuotaConfigInstallsNothing(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	wt := filepath.Join(dir, "wt-feat-1")

	for name, cfg := range map[string]Config{
		"zero config":    {RepoDir: repo, SessionFactory: fakeWorkerSessionFactory()},
		"window only":    {RepoDir: repo, SessionFactory: fakeWorkerSessionFactory(), PerWorkerQuotaWindow: time.Hour},
		"hard axes only": {RepoDir: repo, SessionFactory: fakeWorkerSessionFactory(), PerWorkerMaxSteps: 3},
	} {
		t.Run(name, func(t *testing.T) {
			sess, err := cfg.newWorkerSession(context.Background(), "test", "test-model", "prompt", wt, nil)
			if err != nil {
				t.Fatalf("newWorkerSession: %v", err)
			}
			if name == "hard axes only" {
				if sess.UsageBudget() == nil {
					t.Fatal("hard axes config must install a usage budget (unchanged behaviour)")
				}
				return
			}
			if sess.UsageBudget() != nil {
				t.Fatalf("budget = %+v, want nil (nothing installed)", sess.UsageBudget().Limits())
			}
		})
	}
}
