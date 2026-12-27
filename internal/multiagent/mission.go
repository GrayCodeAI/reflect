package mission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	"github.com/google/uuid"
)

// Mission represents a multi-agent orchestration run.
type Mission struct {
	Checking    string `json:"checking,omitempty"`
	journal     *missionJournal
	Open        bool               `json:"open,omitempty"`
	Active      map[string]Attempt `json:"active,omitempty"`
	Reviews     []Review           `json:"reviews,omitempty"`
	ID          string             `json:"id"`
	Prompt      string             `json:"prompt"`
	Dir         string             `json:"dir"`
	Features    []Feature          `json:"features"`
	WaveJoins   []WaveJoin         `json:"wave_joins,omitempty"`
	Status      Status             `json:"status"`
	StartedAt   time.Time          `json:"started_at"`
	CompletedAt time.Time          `json:"completed_at,omitempty"`
	Config      Config             `json:"config"`

	// ApprovalGate is an optional typed human-in-the-loop gate that intercepts
	// tool calls matching a flagged risk category before they execute.
	// When nil the gate is a no-op and all tool calls proceed automatically.
	ApprovalGate *MissionApprovalGate `json:"-"`

	// pathLedger pre-claims declared paths before worker dispatch and
	// records actual changed files after completion, so overlapping
	// changes between parallel branches are denied pre-flight and any
	// residue surfaces before merge (Luvus-style file-path reservation /
	// dependent-task coordination). Nil until first use; guarded by mu.
	pathLedger *PathReservationLedger

	// messenger carries parent↔worker lifecycle notices (dispatch,
	// started, complete, failed, blocked, overlap). Guarded by mu for
	// creation; the messenger itself is thread-safe. Nil until first use.
	messenger *FamilyMessenger

	mu sync.Mutex
}

// Config controls mission orchestration behavior.
type Config struct {
	trackCheckout    func(id, branch, base, dir string) error
	MaxWorkers       int           `json:"max_workers"`
	WorkerModel      string        `json:"worker_model"`
	ValidatorModel   string        `json:"validator_model"`
	RepoDir          string        `json:"repo_dir"`
	ReviewBase       string        `json:"-"` // Original revision for cumulative file lists on repair branches.
	BaseBranch       string        `json:"base_branch"`
	AutonomyLevel    int           `json:"autonomy_level"`
	SkipValidation   bool          `json:"skip_validation"`
	PerWorkerTimeout time.Duration `json:"per_worker_timeout,omitempty"`
	// PerWorkerMaxSteps / PerWorkerTokenBudget (P1-11/G17): per-worker
	// UsageLimits drawn from the invocation's usage_limits settings by the
	// cmd layer. Applied to every worker session in newWorkerSession;
	// 0 = unlimited. Wall-clock per worker remains PerWorkerTimeout.
	PerWorkerMaxSteps    int `json:"per_worker_max_steps,omitempty"`
	PerWorkerTokenBudget int `json:"per_worker_token_budget,omitempty"`
	// Per-worker project/agent quota axes + window (soft ceilings over
	// persisted counters, mapped by the cmd layer alongside the hard axes
	// above). Workers charge the canonical QuotaProjectKey — the source
	// repo (RepoDir), never their ephemeral worktree — so project spend
	// accrues across features and retries. 0/unset = no quota tracking;
	// a window alone enables nothing (engine QuotaEnabled gate).
	PerWorkerProjectTokenQuota   int           `json:"per_worker_project_token_quota,omitempty"`
	PerWorkerProjectCostQuotaUSD float64       `json:"per_worker_project_cost_quota_usd,omitempty"`
	PerWorkerAgentTokenQuota     int           `json:"per_worker_agent_token_quota,omitempty"`
	PerWorkerAgentCostQuotaUSD   float64       `json:"per_worker_agent_cost_quota_usd,omitempty"`
	PerWorkerQuotaWindow         time.Duration `json:"per_worker_quota_window,omitempty"`
	// QuotaProjectKey optionally overrides the canonical project quota
	// key (default: canonicalised RepoDir). Hosts/tests only.
	QuotaProjectKey string `json:"quota_project_key,omitempty"`
	// QuotaPath optionally overrides the persisted quota-counter file
	// for worker sessions (default: engine default). Hosts/tests only;
	// never loaded from settings files.
	QuotaPath         string `json:"quota_path,omitempty"`
	MaxRetriesPerFeat int    `json:"max_retries_per_feat,omitempty"`
	// RetryBaseBackoff controls the exponential retry delay between failed worker
	// attempts. Defaults to 1s when unset (2^attempt * base).
	RetryBaseBackoff time.Duration `json:"retry_base_backoff,omitempty"`
	// SessionFactory binds the invocation's harness to each worker or validator.
	// The role supplies its own maximum tool set to this host callback.
	SessionFactory WorkerSessionFactory `json:"-"`
	// OutputValidator, when set, validates a successful worker handoff. A failed
	// validation is treated as a retryable worker failure and feeds the
	// RetryCount/backoff machinery.
	OutputValidator func(*Handoff) error `json:"-"`

	// Messenger, when non-nil, is the family messenger workers use for
	// parent↔worker lifecycle notices. When nil the mission creates one
	// with mission-sized rate buckets at run time. Never serialized.
	Messenger *FamilyMessenger `json:"-"`

	// ApprovalGate, when non-nil, intercepts risky tool calls (network,
	// destructive file ops) in workers: the worker blocks until the operator
	// responds. Never serialized — wired at run time from Mission.ApprovalGate.
	ApprovalGate *MissionApprovalGate `json:"-"`

	// MissionID is stamped by Run/RunWaves with the owning mission's ID so
	// workers can attribute their usage-ledger records to this mission
	// (per-helper cost reporting). Additive; empty for configs built outside
	// a mission run.
	MissionID string `json:"mission_id,omitempty"`

	// ParentSession, when non-nil, carries the parent session/journal for
	// delegated policy inheritance (DSH 2.4). Never serialized.
	ParentSession any `json:"-"`

	// Staged pipeline configuration (oh-my-claudecode-style team workflow).
	PRDModel          string `json:"prd_model,omitempty"`
	FixModel          string `json:"fix_model,omitempty"`
	MaxFixAttempts    int    `json:"max_fix_attempts,omitempty"` // default 3
	EnablePRDPhase    bool   `json:"enable_prd_phase,omitempty"`
	EnableVerifyPhase bool   `json:"enable_verify_phase,omitempty"`
}

// Status represents the mission lifecycle.
type Status string

const (
	StatusPlanning    Status = "planning"
	StatusPlanningPRD Status = "planning_prd"
	StatusRunning     Status = "running"
	StatusExecuting   Status = "executing"
	StatusVerifying   Status = "verifying"
	StatusFixing      Status = "fixing"
	StatusValidating  Status = "validating"
	StatusCompleted   Status = "completed"
	StatusInterrupted Status = "interrupted"
	StatusFailed      Status = "failed"
	StatusPartial     Status = "partial"
)

// Attempt records what remains accessible even when the worker fails.
type Attempt struct {
	Base         string `json:"base,omitempty"`
	Branch       string `json:"branch"`
	CommitID     string `json:"commit_id,omitempty"`
	RepoPath     string `json:"repo_path,omitempty"`
	Failure      string `json:"failure,omitempty"`
	Verification string `json:"verification,omitempty"`
}

func (f *Feature) recordAttempt(base string, h *Handoff, err error) {
	a := Attempt{Branch: f.Branch, Base: base}
	if h != nil {
		a.CommitID, a.RepoPath = h.CommitID, h.RepoPath
	}
	if err != nil {
		a.Failure = verifyloop.Snippet(err.Error(), 500)
	}
	f.Attempts = append(f.Attempts, a)
}

// Feature is a discrete unit of work assigned to a worker.
type Feature struct {
	Attempts           []Attempt     `json:"attempts,omitempty"`
	ID                 string        `json:"id"`
	Description        string        `json:"description"`
	ExpectedBehavior   string        `json:"expected_behavior"`
	Branch             string        `json:"branch"`
	WorkerSessionID    string        `json:"worker_session_id,omitempty"`
	Status             FeatureStatus `json:"status"`
	Handoff            *Handoff      `json:"handoff,omitempty"`
	StartedAt          time.Time     `json:"started_at,omitempty"`
	CompletedAt        time.Time     `json:"completed_at,omitempty"`
	PRD                string        `json:"prd,omitempty"`                 // generated product requirements
	VerificationResult string        `json:"verification_result,omitempty"` // verify-phase outcome
	FixAttempts        int           `json:"fix_attempts,omitempty"`        // number of fix passes applied
	RetryCount         int           `json:"retry_count,omitempty"`         // worker retries before success/failure
	OutputSchema       string        `json:"output_schema,omitempty"`       // optional structured-output contract for worker artifacts
	// DeclaredPaths are the repo-relative paths/globs this feature expects
	// to touch, declared at plan time. runFeatureSet pre-claims them in the
	// path ledger before dispatch; an overlap with another feature's claim
	// blocks this feature pre-flight instead of colliding at merge.
	DeclaredPaths []string `json:"declared_paths,omitempty"`
	// BlockedReason explains a FeatureBlocked outcome (the pre-claim error).
	BlockedReason string `json:"blocked_reason,omitempty"`
	// OverlapWarning records a post-completion conflict between this
	// feature's actual FilesChanged and another feature's claim. The
	// feature still completed; DetectOverlaps remains the merge-time
	// backstop that reports the pair.
	OverlapWarning string `json:"overlap_warning,omitempty"`
}

// FeatureStatus tracks individual feature progress.
type FeatureStatus string

const (
	FeaturePending    FeatureStatus = "pending"
	FeatureInProgress FeatureStatus = "in_progress"
	FeatureCompleted  FeatureStatus = "completed"
	FeatureFailed     FeatureStatus = "failed"
	// FeatureBlocked: pre-claim denied before dispatch because a declared
	// path/glob overlapped another feature's claim. The worker never ran;
	// see Feature.BlockedReason. Replanning (or a later run after the
	// holder released) is required — it is not retried as a worker failure.
	FeatureBlocked FeatureStatus = "blocked"
)

// Handoff is the structured report a worker produces upon completion.
type Handoff struct {
	CommitID     string   `json:"commit_id,omitempty"`
	RepoPath     string   `json:"repo_path,omitempty"`
	Summary      string   `json:"summary"`
	FilesChanged []string `json:"files_changed,omitempty"`
	TestsPassed  bool     `json:"tests_passed"`
	Attempts     int      `json:"attempts,omitempty"` // worker attempts consumed
}

// WaveJoin is the deterministic join record for one scheduling wave.
type WaveJoin struct {
	VerificationFailed bool      `json:"verification_failed,omitempty"`
	Wave               int       `json:"wave"`
	FeatureIDs         []string  `json:"feature_ids"`
	CompletedIDs       []string  `json:"completed_ids,omitempty"`
	FailedIDs          []string  `json:"failed_ids,omitempty"`
	BlockedIDs         []string  `json:"blocked_ids,omitempty"`
	StartedAt          time.Time `json:"started_at"`
	CompletedAt        time.Time `json:"completed_at"`
	Summary            string    `json:"summary"`
}

// WorkerFunc is the function type that the orchestrator calls for each feature.
// It receives the feature and mission dir, and returns a handoff or error.
type WorkerFunc func(ctx context.Context, feature *Feature, missionDir string, cfg Config) (*Handoff, error)

// New creates a new mission from a prompt and configuration.
func New(prompt string, cfg Config) *Mission {
	if cfg.MaxWorkers <= 0 {
		cfg.MaxWorkers = 4
	}
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	if cfg.MaxFixAttempts <= 0 {
		cfg.MaxFixAttempts = 3
	}
	return &Mission{
		ID:        uuid.New().String()[:8],
		Prompt:    prompt,
		Status:    StatusPlanning,
		StartedAt: time.Now(),
		Config:    cfg,
	}
}

// Plan decomposes the mission prompt into features.
// planFn is called with the prompt and should return a list of features.
type PlanFunc func(ctx context.Context, prompt string) ([]Feature, error)

func (m *Mission) Plan(ctx context.Context, planFn PlanFunc) error {
	features, err := planFn(ctx, m.Prompt)
	if err != nil {
		m.Status = StatusFailed
		return fmt.Errorf("planning failed: %w", err)
	}
	for i := range features {
		if features[i].ID == "" {
			features[i].ID = fmt.Sprintf("feat-%d", i+1)
		}
		features[i].Status = FeaturePending
		features[i].Branch = fmt.Sprintf("reflect-mission/%s/%s", m.ID, features[i].ID)
	}
	m.Features = features
	return nil
}

// Run executes all features in parallel using workerFn.
func (m *Mission) Run(ctx context.Context, workerFn WorkerFunc) error {
	m.mu.Lock()
	m.Status = StatusRunning
	// A gate set directly on the Mission (m.ApprovalGate) must reach the
	// workers, which only see m.Config.
	if m.ApprovalGate != nil {
		m.Config.ApprovalGate = m.ApprovalGate
	}
	m.mu.Unlock()

	missionDir, err := m.ensureRunDir()
	if err != nil {
		return err
	}
	if err := m.runFeatureSet(ctx, workerFn, missionDir, m.featurePointers()); err != nil {
		return err
	}
	m.recomputeStatus()
	if err := m.persistState(); err != nil {
		return err
	}
	return m.persistPortableGraph()
}

func (m *Mission) ensureRunDir() (string, error) {
	if m.Dir != "" {
		return m.Dir, m.persistState()
	}
	missionDir, err := m.createDir()
	if err != nil {
		return "", err
	}
	m.Dir = missionDir
	return missionDir, m.persistState()
}

func (m *Mission) featurePointers() []*Feature {
	features := make([]*Feature, 0, len(m.Features))
	for i := range m.Features {
		features = append(features, &m.Features[i])
	}
	return features
}

// preclaimDeclaredPaths reserves each feature's DeclaredPaths (paths or
// globs) in feature order before any worker is dispatched. An overlap
// with an earlier claim marks the feature FeatureBlocked with the
// reservation error as its BlockedReason — a clear, persisted result the
// caller must replan around — and notifies the parent via the family
// messenger. It never just logs. Features with no declared paths keep
// the legacy behaviour (no claim, always dispatched). Claims are held
// for the whole feature set (across retries, until the wave joins),
// so later waves may claim the same paths sequentially.
func (m *Mission) preclaimDeclaredPaths(features []*Feature) {
	m.mu.Lock()
	if m.pathLedger == nil {
		m.pathLedger = NewPathReservationLedger()
	}
	ledger := m.pathLedger
	m.mu.Unlock()

	blockedAny := false
	for _, feat := range features {
		if feat.Status == FeatureCompleted {
			continue
		}
		if len(feat.DeclaredPaths) == 0 {
			if feat.Status == FeatureBlocked {
				feat.Status = FeaturePending
				feat.BlockedReason = ""
			}
			continue
		}
		if err := ledger.Reserve(feat.ID, feat.ID, feat.DeclaredPaths); err != nil {
			reason := fmt.Sprintf("pre-claim denied: %v", err)
			feat.Status = FeatureBlocked
			feat.BlockedReason = reason
			feat.CompletedAt = time.Now()
			blockedAny = true
			m.notifyParent(feat.ID, fmt.Sprintf("blocked: feature %s %s", feat.ID, reason))
			continue
		}
		if feat.Status == FeatureBlocked {
			// A re-run after the holder released its claim: clear the
			// stale block and let the worker dispatch normally.
			feat.Status = FeaturePending
			feat.BlockedReason = ""
		}
	}
	if blockedAny {
		if persistErr := m.persistState(); persistErr != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to persist mission state: %v\n", persistErr)
		}
	}
}

func (m *Mission) workerContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if m.Config.PerWorkerTimeout > 0 {
		return context.WithTimeout(ctx, m.Config.PerWorkerTimeout)
	}
	return ctx, func() {}
}

func (m *Mission) runFeatureSet(ctx context.Context, workerFn WorkerFunc, missionDir string, features []*Feature) error {
	// Stamp the mission identity into the worker config before any worker
	// forks so every worker copy carries it for usage-ledger attribution.
	// The orchestrator goroutine is the only writer at this point.
	if m.Config.MissionID == "" {
		m.Config.MissionID = m.ID
	}
	// Pre-claim declared paths sequentially, in feature order, before any
	// worker goroutine launches: the first claim wins and overlapping
	// later features are blocked pre-flight (never dispatched) instead of
	// colliding at merge. Features without declared paths are unaffected.
	m.registerFamily(features)
	m.preclaimDeclaredPaths(features)
	workerCfg := m.Config
	workerCfg.BaseBranch = m.workerBase()
	sem := make(chan struct{}, m.Config.MaxWorkers)
	var wg sync.WaitGroup

	for _, feat := range features {
		wg.Add(1)
		go func(feat *Feature) {
			defer wg.Done()
			if feat.Status == FeatureCompleted || feat.Status == FeatureBlocked {
				return
			}

			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				m.mu.Lock()
				feat.Status = FeatureFailed
				feat.CompletedAt = time.Now()
				m.mu.Unlock()
				m.notifyParent(feat.ID, fmt.Sprintf("failed: feature %s err=%v", feat.ID, ctx.Err()))
				return
			}
			defer func() { <-sem }()

			m.mu.Lock()
			feat.Status = FeatureInProgress
			feat.StartedAt = time.Now()
			maxRetries := m.Config.MaxRetriesPerFeat
			if maxRetries <= 0 {
				maxRetries = 2
			}
			m.mu.Unlock()

			// Family-messenger lifecycle: parent dispatches, worker
			// reports its start. Best-effort (rate buckets may drop).
			m.notifyWorker(feat.ID, dispatchMessage(feat))
			m.notifyParent(feat.ID, fmt.Sprintf("started: feature %s", feat.ID))

			var handoff *Handoff
			var err error
		retryLoop:
			for attempt := 0; attempt <= maxRetries; attempt++ {
				// Each attempt gets a unique branch (H9): feature.Branch is
				// deterministic, and a failed attempt's worktree removal does
				// not remove the branch ref, so `git worktree add -b` on
				// retry 2+ failed with "already exists" — every retry was
				// guaranteed to fail and leaked the branch. Attempt-suffixed
				// names keep retries separate and preserve earlier commits.
				m.mu.Lock()
				feat.Branch = fmt.Sprintf("reflect-mission/%s/%s/attempt-%d", m.ID, feat.ID, attempt+1)
				m.mu.Unlock()

				workerCtx, cancel := m.workerContext(ctx)
				handoff, err = workerFn(workerCtx, feat, missionDir, workerCfg)
				if workerCtx.Err() != nil {
					err = workerCtx.Err()
				} else if err == nil && handoff == nil {
					err = errors.New("worker returned no handoff")
				}
				cancel()
				m.mu.Lock()
				feat.RetryCount = attempt
				m.mu.Unlock()
				if handoff != nil {
					handoff.Attempts = attempt + 1
				}
				if err == nil && m.Config.OutputValidator != nil && handoff != nil {
					if vErr := m.Config.OutputValidator(handoff); vErr != nil {
						err = fmt.Errorf("output validation: %w", vErr)
					}
				}
				m.mu.Lock()
				feat.recordAttempt(workerCfg.BaseBranch, handoff, err)
				delete(m.Active, feat.ID)
				m.mu.Unlock()
				// An implementation may already have side effects. A retained
				// checkout needs review, not an automatic repeat of the task.
				if err == nil || ctx.Err() != nil || (handoff != nil && handoff.RepoPath != "") {
					break
				}
				if attempt < maxRetries {
					base := m.Config.RetryBaseBackoff
					if base <= 0 {
						base = time.Second
					}
					delay := time.Duration(1<<attempt) * base
					select {
					case <-time.After(delay):
					case <-ctx.Done():
						err = ctx.Err()
						break retryLoop
					}
				}
			}

			m.mu.Lock()
			overlapWarning := ""
			if err != nil {
				feat.Status = FeatureFailed
				feat.Handoff = nil
			} else {
				feat.Status = FeatureCompleted
				feat.Handoff = handoff
				// Record this branch's actual touched files against the
				// ledger. A conflict with another feature's claim means
				// the worker touched a path it did not (or also)
				// declare — surface it on the feature and to the parent
				// instead of discarding the error; DetectOverlaps stays
				// the merge-time backstop for the pair.
				if len(handoff.FilesChanged) > 0 && m.pathLedger != nil {
					if rErr := m.pathLedger.Reserve(feat.ID, feat.ID, handoff.FilesChanged); rErr != nil {
						overlapWarning = rErr.Error()
						feat.OverlapWarning = overlapWarning
					}
				}
			}
			feat.CompletedAt = time.Now()
			m.mu.Unlock()

			// Family-messenger lifecycle notices (best-effort).
			if err != nil {
				m.notifyParent(feat.ID, fmt.Sprintf("failed: feature %s err=%v", feat.ID, verifyloop.Snippet(err.Error(), 500)))
			} else {
				summary := ""
				if handoff != nil {
					summary = truncate(handoff.Summary, 200)
				}
				m.notifyParent(feat.ID, fmt.Sprintf("complete: feature %s summary=%q", feat.ID, summary))
			}
			if overlapWarning != "" {
				m.notifyParent(feat.ID, fmt.Sprintf("conflict: feature %s %s", feat.ID, overlapWarning))
			}

			if persistErr := m.persistState(); persistErr != nil {
				fmt.Fprintf(os.Stderr, "warning: failed to persist mission state: %v\n", persistErr)
			}
		}(feat)
	}

	wg.Wait()

	// The wave has joined: release every claim this feature set made
	// (declared pre-claims and actual files recorded at completion), so
	// a later wave can claim the same paths sequentially. Releasing only
	// at the join keeps post-completion overlap detection meaningful
	// inside the wave: an early finisher's actual files stay claimed
	// until its siblings finish.
	m.mu.Lock()
	ledger := m.pathLedger
	m.mu.Unlock()
	if ledger != nil {
		for _, feat := range features {
			ledger.Release(feat.ID)
		}
	}
	return nil
}

// PRDFunc generates a product requirements document for a feature.
type PRDFunc func(ctx context.Context, feature *Feature) (prd string, err error)

// VerifyFunc validates a completed feature's implementation.
// Returns passed=true if the implementation satisfies the feature's expected behavior.
type VerifyFunc func(ctx context.Context, feature *Feature, handoff *Handoff) (passed bool, result string, err error)

// FixFunc attempts to fix a feature that failed verification.
type FixFunc func(ctx context.Context, feature *Feature, verificationResult string, handoff *Handoff) (*Handoff, error)

// GeneratePRD runs the PRD phase: generates a requirements doc for each feature.
func (m *Mission) GeneratePRD(ctx context.Context, prdFn PRDFunc) error {
	m.mu.Lock()
	m.Status = StatusPlanningPRD
	m.mu.Unlock()

	for i := range m.Features {
		feat := &m.Features[i]
		prd, err := prdFn(ctx, feat)
		if err != nil {
			return fmt.Errorf("PRD generation failed for %s: %w", feat.ID, err)
		}
		m.mu.Lock()
		feat.PRD = prd
		m.mu.Unlock()
	}
	return m.persistState()
}

// Verify runs the verify phase: validates each completed feature.
// Features that fail verification are marked FeatureFailed and their result recorded.
func (m *Mission) Verify(ctx context.Context, verifyFn VerifyFunc) error {
	return m.verifyFeatures(ctx, m.featurePointers(), verifyFn)
}

func (m *Mission) verifyFeatures(ctx context.Context, features []*Feature, verifyFn VerifyFunc) error {
	m.mu.Lock()
	m.Status = StatusVerifying
	m.CompletedAt = time.Time{}
	m.mu.Unlock()

	for _, feat := range features {
		if feat.Status != FeatureCompleted {
			continue
		}
		if err := m.verifyAttempt(ctx, feat, verifyFn); err != nil {
			return err
		}
	}
	return m.persistState()
}

func (m *Mission) verifyAttempt(ctx context.Context, feat *Feature, verifyFn VerifyFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.Checking = feat.ID
	if err := m.persistState(); err != nil {
		return err
	}
	checkCtx, cancel := m.workerContext(ctx)
	defer cancel()
	passed, result, err := verifyFn(checkCtx, feat, feat.Handoff)
	if checkCtx.Err() != nil {
		err = checkCtx.Err()
	}
	if err != nil {
		result = verifyloop.Snippet(err.Error(), 500)
	} else if !passed && result == "" {
		result = "verification failed"
	}
	m.mu.Lock()
	m.Checking = ""
	feat.VerificationResult = result
	if n := len(feat.Attempts); n > 0 {
		feat.Attempts[n-1].Verification = result
	}
	if err != nil || !passed {
		feat.Status = FeatureFailed
	} else {
		feat.Status = FeatureCompleted
	}
	m.mu.Unlock()
	if err != nil {
		return fmt.Errorf("verification failed for %s: %w", feat.ID, err)
	}
	return nil
}

// Fix runs the fix loop: for each failed feature with a recorded verification
// result, attempts up to MaxFixAttempts fixes, re-marking the feature completed on success.
func (m *Mission) Fix(ctx context.Context, fixFn FixFunc) error {
	return m.fix(ctx, m.featurePointers(), fixFn, nil)
}

func (m *Mission) fix(ctx context.Context, features []*Feature, fixFn FixFunc, verifyFn VerifyFunc) error {
	m.mu.Lock()
	m.Status = StatusFixing
	maxAttempts := m.Config.MaxFixAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	m.mu.Unlock()

	for _, feat := range features {
		if feat.Status != FeatureFailed || feat.VerificationResult == "" {
			continue
		}
		for feat.FixAttempts < maxAttempts {
			if err := ctx.Err(); err != nil {
				return err
			}
			fixCtx, cancel := m.workerContext(ctx)
			handoff, err := fixFn(fixCtx, feat, feat.VerificationResult, feat.Handoff)
			if fixCtx.Err() != nil {
				err = fixCtx.Err()
			}
			cancel()
			if err == nil && handoff == nil {
				err = errors.New("repair returned no handoff")
			}
			m.mu.Lock()
			feat.FixAttempts++
			base := m.workerBase()
			if feat.Handoff != nil && feat.Handoff.CommitID != "" {
				base = feat.Handoff.CommitID
			}
			feat.recordAttempt(base, handoff, err)
			delete(m.Active, feat.ID)
			if err == nil {
				feat.Handoff = handoff
				feat.VerificationResult = ""
				if verifyFn == nil {
					feat.Status = FeatureCompleted
				}
			}
			m.mu.Unlock()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if handoff != nil && handoff.RepoPath != "" {
					break
				}
				continue
			}
			if verifyFn != nil {
				if err := m.verifyAttempt(ctx, feat, verifyFn); err != nil {
					return err
				}
				if err := m.persistState(); err != nil {
					return err
				}
			}
			if feat.Status == FeatureCompleted {
				break
			}
		}
	}
	return m.persistState()
}

// StagedOption configures RunStaged behavior.
type StagedOption func(*stagedConfig)

type stagedConfig struct {
	prdFn           PRDFunc
	verifyFn        VerifyFunc
	fixFn           FixFunc
	executionWaves  [][]string
	useExecutionDAG bool
	combine         bool
}

// WithPRD supplies the PRD generation function for the staged pipeline.
func WithPRD(fn PRDFunc) StagedOption { return func(c *stagedConfig) { c.prdFn = fn } }

// WithVerify supplies the verification function for the staged pipeline.
func WithVerify(fn VerifyFunc) StagedOption { return func(c *stagedConfig) { c.verifyFn = fn } }

// WithFix supplies the fix function for the staged pipeline.
func WithFix(fn FixFunc) StagedOption { return func(c *stagedConfig) { c.fixFn = fn } }

// WithExecutionWaves selects the validated dependency waves for the staged
// execution phase. The slices are copied so callers may safely reuse or
// mutate their scheduling data after configuring the mission.
func WithExecutionWaves(waves [][]string) StagedOption {
	return func(c *stagedConfig) {
		c.executionWaves = cloneExecutionWaves(waves)
		c.useExecutionDAG = true
	}
}

// RunStaged orchestrates the full team pipeline:
//
//	team-plan (already done via Plan) -> team-prd -> team-exec -> team-verify -> team-fix loop
//
// PRD and verify phases run only when enabled in Config. The fix loop runs when
// a fix function is provided and the verify phase is enabled.
func (m *Mission) RunStaged(ctx context.Context, workerFn WorkerFunc, opts ...StagedOption) error {
	var sc stagedConfig
	for _, opt := range opts {
		opt(&sc)
	}

	// Phase: team-prd
	if m.Config.EnablePRDPhase && sc.prdFn != nil {
		if err := m.GeneratePRD(ctx, sc.prdFn); err != nil {
			return err
		}
	}

	// A dependent wave may start only after its prerequisites pass their
	// checks, including any repairs.
	verify := func(features []*Feature) error {
		if !m.Config.EnableVerifyPhase || sc.verifyFn == nil {
			return ctx.Err()
		}
		if err := m.verifyFeatures(ctx, features, sc.verifyFn); err != nil {
			return err
		}
		if sc.fixFn != nil {
			if err := m.fix(ctx, features, sc.fixFn, sc.verifyFn); err != nil {
				return err
			}
		}
		if sc.combine {
			return m.reviewWave(ctx, features, sc.verifyFn)
		}
		return ctx.Err()
	}
	var err error
	if sc.useExecutionDAG {
		if len(sc.executionWaves) == 0 {
			return fmt.Errorf("staged execution waves are empty")
		}
		err = m.runWaves(ctx, sc.executionWaves, workerFn, verify)
	} else if err = m.Run(ctx, workerFn); err == nil {
		err = verify(m.featurePointers())
	}
	m.recomputeStatus()
	if err != nil || ctx.Err() != nil {
		m.Status = StatusFailed
	}
	return errors.Join(err, ctx.Err(), m.persistState(), m.persistPortableGraph())
}

// recomputeStatus recalculates the mission status from feature statuses.
func (m *Mission) recomputeStatus() {
	completed := 0
	failed := 0
	pending := 0
	blocked := 0
	for _, f := range m.Features {
		switch f.Status {
		case FeatureCompleted:
			completed++
		case FeatureFailed:
			failed++
		case FeatureBlocked:
			// Pre-claim denied: not dispatched, needs replanning. Counts
			// against completion like a failure.
			blocked++
		default:
			pending++
		}
	}
	m.mu.Lock()
	if failed == 0 && pending == 0 && blocked == 0 {
		m.Status = StatusCompleted
	} else if completed == 0 {
		m.Status = StatusFailed
	} else {
		m.Status = StatusPartial
	}
	m.CompletedAt = time.Now()
	m.mu.Unlock()
}

// Summary returns a human-readable summary of the mission.
func (m *Mission) Summary() string {
	completed := 0
	failed := 0
	pending := 0
	blocked := 0
	for _, f := range m.Features {
		switch f.Status {
		case FeatureCompleted:
			completed++
		case FeatureFailed:
			failed++
		case FeatureBlocked:
			blocked++
		default:
			pending++
		}
	}
	duration := m.CompletedAt.Sub(m.StartedAt).Round(time.Second)
	if m.CompletedAt.IsZero() {
		duration = time.Since(m.StartedAt).Round(time.Second)
	}
	status := "completed"
	if pending > 0 || blocked > 0 || (failed > 0 && completed > 0) {
		status = "partial"
	} else if failed > 0 || blocked > 0 {
		status = "failed"
	}
	blockedPart := ""
	if blocked > 0 {
		blockedPart = fmt.Sprintf(", %d blocked", blocked)
	}
	if m.Status == StatusFailed {
		status = "failed"
	}
	if pending > 0 {
		return fmt.Sprintf("Mission %s [%s]: %d/%d features completed, %d failed%s, %d pending (%s)",
			m.ID, status, completed, len(m.Features), failed, blockedPart, pending, duration)
	}
	return fmt.Sprintf("Mission %s [%s]: %d/%d features completed, %d failed%s (%s)",
		m.ID, status, completed, len(m.Features), failed, blockedPart, duration)
}

// DetectOverlaps forecasts merge conflicts by comparing the changed-file sets
// of every completed feature's handoff. Deterministic ordering. Call after a
// wave completes (or before merging branches) to sequence dependent tasks or
// flag conflicts early.
//
// This is the merge-time backstop: declared paths are pre-claimed before
// dispatch (see preclaimDeclaredPaths), but a worker can still touch an
// undeclared file another worker declares or touches — that residue is
// what DetectOverlaps reports here.
func (m *Mission) DetectOverlaps() []Overlap {
	m.mu.Lock()
	defer m.mu.Unlock()
	handoffs := map[string][]string{}
	for i := range m.Features {
		f := &m.Features[i]
		if f.Status == FeatureCompleted && f.Handoff != nil && len(f.Handoff.FilesChanged) > 0 {
			handoffs[f.ID] = f.Handoff.FilesChanged
		}
	}
	return DetectFileOverlaps(handoffs)
}

func (m *Mission) createDir() (string, error) {
	return os.MkdirTemp("", "reflect-mission-"+m.ID+"-")
}

// Cleanup removes the temporary directory after archiving its result.
// Call this after the mission is complete (success or failure) to prevent
// unbounded accumulation of mission artifacts. Safe to call multiple times.
func (m *Mission) Cleanup() error {
	if m.Dir == "" {
		return nil
	}
	if m.journal != nil {
		defer func() {
			_ = m.journal.writer.Close()
			m.journal = nil
			m.Config.trackCheckout = nil
		}()
		m.Open = false
		if m.Status != StatusCompleted && m.Status != StatusFailed && m.Status != StatusPartial {
			m.Status = StatusFailed
			m.CompletedAt = time.Now()
		}
		// Publish the closed snapshot last, after the graph artifacts.
		if err := m.persistState(); err != nil {
			return err
		}
	}
	// Preserve the original if the durable copy cannot be written.
	durableDir := filepath.Join(storage.StateDir(), "missions", m.ID)
	if m.journal != nil {
		durableDir = m.journal.dir
	}
	for _, name := range []string{portableGraphFilename, "mission.gasp.json", "mission.json"} {
		data, err := os.ReadFile(filepath.Join(m.Dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.MkdirAll(durableDir, 0o700); err != nil {
			return err
		}
		if err := installtxn.WriteFileAtomically(filepath.Join(durableDir, name), data, 0o600); err != nil {
			return err
		}
	}
	err := os.RemoveAll(m.Dir)
	if err == nil {
		m.Dir = ""
	}
	return err
}

func (m *Mission) persistState() error {
	if m.Dir == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.persistLocked()
}

func (m *Mission) persistLocked() error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := installtxn.WriteFileAtomically(filepath.Join(m.Dir, "mission.json"), data, 0o600); err != nil {
		return err
	}
	if m.Open && m.journal != nil {
		return installtxn.WriteFileAtomically(filepath.Join(m.journal.dir, "mission.json"), data, 0o600)
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Durable workflow (LangGraph-style) — named step boundaries, state persistence
// across failures, explicit human-in-the-loop checkpoint gates, and resume from
// the last completed step on restart.
//
// A Workflow is a linear sequence of named steps. After every step completes,
// the workflow state is persisted to disk (workflow.json) alongside the mission
// JSON store. If the process crashes mid-run, Resume picks up from the first
// step that has not reached StepCompleted. Steps may be marked as human-in-the-
// loop gates: when reached, the workflow halts with ErrAwaitingApproval until an
// operator calls Approve (or Reject), making the gate decision itself durable.
// ─────────────────────────────────────────────────────────────────────────────

// StepStatus tracks the lifecycle of a single workflow step.
type StepStatus string

const (
	StepPending        StepStatus = "pending"
	StepRunning        StepStatus = "running"
	StepCompleted      StepStatus = "completed"
	StepFailed         StepStatus = "failed"
	StepAwaitingApprov StepStatus = "awaiting_approval"
	StepRejected       StepStatus = "rejected"
)

// ErrAwaitingApproval is returned by Workflow.Run when execution halts at a
// human-in-the-loop checkpoint gate. The workflow state is durable at this
// point: a later Resume after Approve/Reject continues from the gate.
var ErrAwaitingApproval = errors.New("workflow halted: awaiting human approval at checkpoint gate")

// WorkflowStep is a durable, named unit of work in a Workflow.
type WorkflowStep struct {
	Name        string     `json:"name"`
	Status      StepStatus `json:"status"`
	HumanGate   bool       `json:"human_gate,omitempty"` // requires Approve before running
	Approved    bool       `json:"approved,omitempty"`
	StartedAt   time.Time  `json:"started_at,omitempty"`
	CompletedAt time.Time  `json:"completed_at,omitempty"`
	Attempts    int        `json:"attempts,omitempty"`
	Error       string     `json:"error,omitempty"`
	// Output is an opaque, JSON-serializable result the step produced. It is
	// persisted so resumed runs can read prior step output without re-running.
	Output json.RawMessage `json:"output,omitempty"`
}

// StepFunc executes a single workflow step. The returned bytes (may be nil) are
// persisted as the step's durable Output.
type StepFunc func(ctx context.Context, state *WorkflowState) (output json.RawMessage, err error)

// WorkflowState is the durable, serializable state of a Workflow. The bag of
// shared values (Values) lets steps pass data forward across restarts.
type WorkflowState struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Steps     []WorkflowStep    `json:"steps"`
	Values    map[string]string `json:"values,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	Dir       string            `json:"-"`
}

// Workflow is a durable, resumable sequence of named steps.
type Workflow struct {
	state *WorkflowState
	funcs map[string]StepFunc
	mu    sync.Mutex
}

// NewWorkflow creates a durable workflow with the given name and ordered step
// definitions. Each definition contributes a named step and its executor. dir
// is where workflow.json is persisted; if empty, persistence is skipped.
type StepDef struct {
	Name      string
	Fn        StepFunc
	HumanGate bool
}

// NewWorkflow constructs a Workflow from ordered step definitions.
func NewWorkflow(name, dir string, defs ...StepDef) *Workflow {
	steps := make([]WorkflowStep, 0, len(defs))
	funcs := make(map[string]StepFunc, len(defs))
	for _, d := range defs {
		steps = append(steps, WorkflowStep{
			Name:      d.Name,
			Status:    StepPending,
			HumanGate: d.HumanGate,
		})
		funcs[d.Name] = d.Fn
	}
	return &Workflow{
		state: &WorkflowState{
			ID:        uuid.New().String()[:8],
			Name:      name,
			Steps:     steps,
			Values:    map[string]string{},
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
			Dir:       dir,
		},
		funcs: funcs,
	}
}

// workflowStatePath returns the on-disk location of a workflow's durable state.
func workflowStatePath(dir string) string {
	return filepath.Join(dir, "workflow.json")
}

// LoadWorkflow reads a previously persisted workflow from dir and rebinds the
// supplied step executors by name. Steps whose names are not present in defs are
// left without an executor (Resume will error if it needs to run them).
func LoadWorkflow(dir string, defs ...StepDef) (*Workflow, error) {
	data, err := os.ReadFile(workflowStatePath(dir))
	if err != nil {
		return nil, err
	}
	var st WorkflowState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse workflow state: %w", err)
	}
	st.Dir = dir
	if st.Values == nil {
		st.Values = map[string]string{}
	}
	funcs := make(map[string]StepFunc, len(defs))
	for _, d := range defs {
		funcs[d.Name] = d.Fn
		// Reconcile HumanGate flag from the definition (executors aren't persisted).
		for i := range st.Steps {
			if st.Steps[i].Name == d.Name {
				st.Steps[i].HumanGate = d.HumanGate
			}
		}
	}
	return &Workflow{state: &st, funcs: funcs}, nil
}

// State returns a snapshot pointer to the workflow's durable state.
func (w *Workflow) State() *WorkflowState { return w.state }

// persist writes the workflow state to disk atomically (temp + rename). It is a
// no-op when Dir is empty. Callers must NOT hold w.mu (it locks internally).
func (w *Workflow) persist() error {
	w.mu.Lock()
	if w.state.Dir == "" {
		w.mu.Unlock()
		return nil
	}
	w.state.UpdatedAt = time.Now()
	dir := w.state.Dir
	data, err := json.MarshalIndent(w.state, "", "  ")
	w.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	target := workflowStatePath(dir)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// nextRunnable returns the index of the first step that still needs to run, or
// -1 if all steps are completed. A failed or rejected step is considered
// runnable again (resume retries it).
func (w *Workflow) nextRunnable() int {
	for i := range w.state.Steps {
		switch w.state.Steps[i].Status {
		case StepCompleted:
			continue
		default:
			return i
		}
	}
	return -1
}

// Run executes steps from the first non-completed step to the end. It persists
// after every step transition so a crash leaves a resumable state. When it
// reaches an un-approved human gate it persists StepAwaitingApprov and returns
// ErrAwaitingApproval. Resume is an alias for Run after Approve.
func (w *Workflow) Run(ctx context.Context) error {
	for {
		w.mu.Lock()
		idx := w.nextRunnable()
		w.mu.Unlock()
		if idx < 0 {
			return w.persist() // all completed
		}

		w.mu.Lock()
		step := &w.state.Steps[idx]

		// Human-in-the-loop gate: halt durably until approved.
		if step.HumanGate && !step.Approved {
			step.Status = StepAwaitingApprov
			w.mu.Unlock()
			if err := w.persist(); err != nil {
				return err
			}
			return ErrAwaitingApproval
		}
		if step.Status == StepRejected {
			w.mu.Unlock()
			return fmt.Errorf("workflow halted: step %q was rejected", step.Name)
		}

		fn := w.funcs[step.Name]
		step.Status = StepRunning
		step.StartedAt = time.Now()
		step.Attempts++
		state := w.state
		w.mu.Unlock()

		if err := w.persist(); err != nil {
			return err
		}

		if fn == nil {
			w.mu.Lock()
			step.Status = StepFailed
			step.Error = "no executor bound for step"
			w.mu.Unlock()
			_ = w.persist()
			return fmt.Errorf("workflow step %q has no executor", step.Name)
		}

		if err := ctx.Err(); err != nil {
			w.mu.Lock()
			step.Status = StepFailed
			step.Error = err.Error()
			w.mu.Unlock()
			_ = w.persist()
			return err
		}

		output, err := fn(ctx, state)

		w.mu.Lock()
		if err != nil {
			step.Status = StepFailed
			step.Error = err.Error()
			w.mu.Unlock()
			_ = w.persist()
			return fmt.Errorf("workflow step %q failed: %w", step.Name, err)
		}
		step.Status = StepCompleted
		step.Error = ""
		step.Output = output
		step.CompletedAt = time.Now()
		w.mu.Unlock()

		if err := w.persist(); err != nil {
			return err
		}
	}
}

// Resume continues a workflow from the last completed step. It is identical to
// Run; the name documents intent at call sites after a restart.
func (w *Workflow) Resume(ctx context.Context) error { return w.Run(ctx) }

// Approve records human approval for the named gate step, making the decision
// durable, so a subsequent Resume proceeds past the gate.
func (w *Workflow) Approve(name string) error {
	w.mu.Lock()
	for i := range w.state.Steps {
		if w.state.Steps[i].Name == name {
			if !w.state.Steps[i].HumanGate {
				w.mu.Unlock()
				return fmt.Errorf("step %q is not a human-in-the-loop gate", name)
			}
			w.state.Steps[i].Approved = true
			w.state.Steps[i].Status = StepPending
			w.mu.Unlock()
			return w.persist()
		}
	}
	w.mu.Unlock()
	return fmt.Errorf("workflow step %q not found", name)
}

// Reject records a human rejection for the named gate step. A rejected gate
// halts the workflow on the next Run/Resume.
func (w *Workflow) Reject(name string) error {
	w.mu.Lock()
	for i := range w.state.Steps {
		if w.state.Steps[i].Name == name {
			w.state.Steps[i].Approved = false
			w.state.Steps[i].Status = StepRejected
			w.mu.Unlock()
			return w.persist()
		}
	}
	w.mu.Unlock()
	return fmt.Errorf("workflow step %q not found", name)
}

// LastCompletedStep returns the name of the most recently completed step, or ""
// if none have completed yet. Useful for reporting resume points.
func (w *Workflow) LastCompletedStep() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	last := ""
	for i := range w.state.Steps {
		if w.state.Steps[i].Status == StepCompleted {
			last = w.state.Steps[i].Name
		}
	}
	return last
}

// Done reports whether every step has reached StepCompleted.
func (w *Workflow) Done() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.nextRunnable() < 0
}
