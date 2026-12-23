// Package forge provides provider-neutral change-request (GitHub PR / GitLab MR)
// inspection, session binding, and lifecycle helpers ported from DeepSeek-Harness
// experimental/forge, forge-github, forge-gitlab, and forge-session.
package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

type ChangeRequestState string

const (
	StateOpen   ChangeRequestState = "open"
	StateClosed ChangeRequestState = "closed"
	StateMerged ChangeRequestState = "merged"
)

type ChecksRollup string

const (
	ChecksNone    ChecksRollup = "none"
	ChecksPending ChecksRollup = "pending"
	ChecksSuccess ChecksRollup = "success"
	ChecksFailure ChecksRollup = "failure"
)

type Mergeability string

const (
	Mergeable   Mergeability = "mergeable"
	Conflicting Mergeability = "conflicting"
	MergeUnk    Mergeability = "unknown"
)

type ReviewDecision string

const (
	ReviewApproved         ReviewDecision = "approved"
	ReviewChangesRequested ReviewDecision = "changes-requested"
	ReviewRequired         ReviewDecision = "review-required"
	ReviewNone             ReviewDecision = "none"
)

// Repository identifies a git forge repository parsed from a remote URL.
type Repository struct {
	Forge string `json:"forge"` // "github" | "gitlab"
	Host  string `json:"host"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

func (r Repository) Slug() string {
	return r.Owner + "/" + r.Name
}

// ChangeRequestRef identifies one PR/MR inside a Repository.
type ChangeRequestRef struct {
	Repository Repository `json:"repository"`
	Number     int        `json:"number"`
}

// ChangeRequestCheck represents one CI check run or commit status.
type ChangeRequestCheck struct {
	Name   string `json:"name"`
	State  string `json:"state"` // pending | success | failure | neutral | skipped | cancelled
	URL    string `json:"url,omitempty"`
	Bucket string `json:"bucket,omitempty"`
}

// ChangeRequestSnapshot captures the live normalized state of a PR or MR.
type ChangeRequestSnapshot struct {
	Ref            ChangeRequestRef     `json:"ref"`
	URL            string               `json:"url"`
	Title          string               `json:"title"`
	State          ChangeRequestState   `json:"state"`
	Draft          bool                 `json:"draft"`
	BaseBranch     string               `json:"base_branch"`
	HeadBranch     string               `json:"head_branch"`
	Mergeability   Mergeability         `json:"mergeability"`
	ReviewDecision ReviewDecision       `json:"review_decision"`
	ChecksRollup   ChecksRollup         `json:"checks_rollup"`
	Checks         []ChangeRequestCheck `json:"checks,omitempty"`
	FetchedAt      time.Time            `json:"fetched_at"`
}

// CmdRunner abstracts external CLI invocations (`gh`, `glab`, `git`) for testing.
type CmdRunner func(ctx context.Context, dir, bin string, args ...string) ([]byte, error)

func defaultCmdRunner(ctx context.Context, dir, bin string, args ...string) ([]byte, error) {
	switch bin {
	case "git", "gh", "glab":
	default:
		return nil, fmt.Errorf("unsupported forge executable %q", bin)
	}
	rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(rCtx, bin, args...) // #nosec G204 -- allowlisted forge/git binary with structured args
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w (%s)", bin, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// Provider abstracts GitHub and GitLab change-request operations.
type Provider interface {
	Kind() string
	ViewCurrent(ctx context.Context, dir string) (*ChangeRequestSnapshot, error)
	View(ctx context.Context, dir string, number int) (*ChangeRequestSnapshot, error)
	ListOpen(ctx context.Context, dir string, limit int) ([]ChangeRequestSnapshot, error)
	SetState(ctx context.Context, dir string, number int, action string) error // ready | draft | close | reopen
}

var scpRemoteRe = regexp.MustCompile(`^[^@]+@([^:]+):(.+?)(?:\.git)?$`)

// ParseRemoteURL normalizes HTTPS/SSH/SCP git remote URLs into Repository.
func ParseRemoteURL(rawURL string) (Repository, bool) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return Repository{}, false
	}
	var host, path string
	if m := scpRemoteRe.FindStringSubmatch(s); len(m) == 3 {
		host = strings.ToLower(m[1])
		path = m[2]
	} else {
		for _, pfx := range []string{"https://", "http://", "ssh://"} {
			if strings.HasPrefix(s, pfx) {
				rest := strings.TrimPrefix(s, pfx)
				if at := strings.IndexByte(rest, '@'); at >= 0 {
					if slash := strings.IndexByte(rest, '/'); slash < 0 || at < slash {
						rest = rest[at+1:]
					}
				}
				slash := strings.IndexByte(rest, '/')
				if slash <= 0 {
					return Repository{}, false
				}
				host = strings.ToLower(strings.Split(rest[:slash], ":")[0])
				path = strings.TrimSuffix(rest[slash+1:], ".git")
				break
			}
		}
	}
	path = strings.Trim(path, "/")
	parts := strings.Split(path, "/")
	if host == "" || len(parts) < 2 {
		return Repository{}, false
	}
	forgeKind := "github"
	if strings.Contains(host, "gitlab") {
		forgeKind = "gitlab"
	}
	name := parts[len(parts)-1]
	owner := strings.Join(parts[:len(parts)-1], "/")
	return Repository{Forge: forgeKind, Host: host, Owner: owner, Name: name}, true
}

// DetectRepository inspects `git remote get-url origin` in dir.
func DetectRepository(ctx context.Context, dir string, run CmdRunner) (Repository, bool) {
	if run == nil {
		run = defaultCmdRunner
	}
	out, err := run(ctx, dir, "git", "remote", "get-url", "origin")
	if err != nil {
		return Repository{}, false
	}
	return ParseRemoteURL(string(out))
}

// GitHubProvider invokes `gh` CLI JSON endpoints cleanly.
type GitHubProvider struct {
	Run CmdRunner
}

func (p *GitHubProvider) runner() CmdRunner {
	if p != nil && p.Run != nil {
		return p.Run
	}
	return defaultCmdRunner
}

func (p *GitHubProvider) Kind() string { return "github" }

type ghPRView struct {
	Number         int    `json:"number"`
	Title          string `json:"title"`
	URL            string `json:"url"`
	State          string `json:"state"`
	IsDraft        bool   `json:"isDraft"`
	BaseRefName    string `json:"baseRefName"`
	HeadRefName    string `json:"headRefName"`
	Mergeable      string `json:"mergeable"`
	ReviewDecision string `json:"reviewDecision"`
	StatusCheck    []struct {
		Name       string `json:"name"`
		Context    string `json:"context"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		State      string `json:"state"`
		DetailsURL string `json:"detailsUrl"`
	} `json:"statusCheckRollup"`
}

const ghFields = "number,title,url,state,isDraft,baseRefName,headRefName,mergeable,reviewDecision,statusCheckRollup"

func (p *GitHubProvider) ViewCurrent(ctx context.Context, dir string) (*ChangeRequestSnapshot, error) {
	repo, _ := DetectRepository(ctx, dir, p.runner())
	out, err := p.runner()(ctx, dir, "gh", "pr", "view", "--json", ghFields)
	if err != nil {
		return nil, err
	}
	return parseGHPR(out, repo)
}

func (p *GitHubProvider) View(ctx context.Context, dir string, number int) (*ChangeRequestSnapshot, error) {
	repo, _ := DetectRepository(ctx, dir, p.runner())
	out, err := p.runner()(ctx, dir, "gh", "pr", "view", fmt.Sprintf("%d", number), "--json", ghFields)
	if err != nil {
		return nil, err
	}
	return parseGHPR(out, repo)
}

func (p *GitHubProvider) ListOpen(ctx context.Context, dir string, limit int) ([]ChangeRequestSnapshot, error) {
	if limit <= 0 {
		limit = 20
	}
	repo, _ := DetectRepository(ctx, dir, p.runner())
	out, err := p.runner()(ctx, dir, "gh", "pr", "list", "--state", "open", "--limit", fmt.Sprintf("%d", limit), "--json", ghFields)
	if err != nil {
		return nil, err
	}
	var raw []ghPRView
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, err
	}
	snaps := make([]ChangeRequestSnapshot, 0, len(raw))
	for _, r := range raw {
		snaps = append(snaps, normalizeGHPR(r, repo))
	}
	return snaps, nil
}

func (p *GitHubProvider) SetState(ctx context.Context, dir string, number int, action string) error {
	n := fmt.Sprintf("%d", number)
	switch action {
	case "ready":
		_, err := p.runner()(ctx, dir, "gh", "pr", "ready", n)
		return err
	case "draft":
		_, err := p.runner()(ctx, dir, "gh", "pr", "ready", "--undo", n)
		return err
	case "close":
		_, err := p.runner()(ctx, dir, "gh", "pr", "close", n)
		return err
	case "reopen":
		_, err := p.runner()(ctx, dir, "gh", "pr", "reopen", n)
		return err
	default:
		return fmt.Errorf("forge: unsupported state action %q", action)
	}
}

func parseGHPR(raw []byte, repo Repository) (*ChangeRequestSnapshot, error) {
	var pr ghPRView
	if err := json.Unmarshal(raw, &pr); err != nil {
		return nil, fmt.Errorf("parse gh pr json: %w", err)
	}
	snap := normalizeGHPR(pr, repo)
	return &snap, nil
}

func normalizeGHPR(pr ghPRView, repo Repository) ChangeRequestSnapshot {
	st := StateOpen
	switch strings.ToUpper(pr.State) {
	case "MERGED":
		st = StateMerged
	case "CLOSED":
		st = StateClosed
	}
	mg := MergeUnk
	switch strings.ToUpper(pr.Mergeable) {
	case "MERGEABLE":
		mg = Mergeable
	case "CONFLICTING":
		mg = Conflicting
	}
	rd := ReviewNone
	switch strings.ToUpper(pr.ReviewDecision) {
	case "APPROVED":
		rd = ReviewApproved
	case "CHANGES_REQUESTED":
		rd = ReviewChangesRequested
	case "REVIEW_REQUIRED":
		rd = ReviewRequired
	}

	checks := make([]ChangeRequestCheck, 0, len(pr.StatusCheck))
	hasPending, hasFail, hasSuccess := false, false, false
	for _, sc := range pr.StatusCheck {
		name := sc.Name
		if name == "" {
			name = sc.Context
		}
		norm := normalizeCheckOutcome(sc.Status, sc.Conclusion, sc.State)
		switch norm {
		case "pending":
			hasPending = true
		case "failure", "cancelled": // like gh and GitHub: a cancelled check did not pass
			hasFail = true
		case "success":
			hasSuccess = true
		}
		checks = append(checks, ChangeRequestCheck{Name: name, State: norm, URL: sc.DetailsURL})
	}
	rollup := ChecksNone
	switch {
	case hasFail:
		rollup = ChecksFailure
	case hasPending:
		rollup = ChecksPending
	case hasSuccess || len(checks) > 0:
		rollup = ChecksSuccess
	}

	return ChangeRequestSnapshot{
		Ref:            ChangeRequestRef{Repository: repo, Number: pr.Number},
		URL:            pr.URL,
		Title:          pr.Title,
		State:          st,
		Draft:          pr.IsDraft,
		BaseBranch:     pr.BaseRefName,
		HeadBranch:     pr.HeadRefName,
		Mergeability:   mg,
		ReviewDecision: rd,
		ChecksRollup:   rollup,
		Checks:         checks,
		FetchedAt:      time.Now(),
	}
}

func normalizeCheckOutcome(status, conclusion, legacyState string) string {
	val := strings.ToUpper(conclusion)
	if val == "" {
		val = strings.ToUpper(legacyState)
	}
	if val == "" {
		val = strings.ToUpper(status)
	}
	switch val {
	case "SUCCESS", "PASS":
		return "success"
	case "FAILURE", "ERROR", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED":
		return "failure"
	case "NEUTRAL":
		return "neutral"
	case "SKIPPED":
		return "skipped"
	case "CANCELLED":
		return "cancelled"
	default:
		return "pending"
	}
}

// GitLabProvider invokes `glab mr` JSON endpoints for GitLab repositories.
type GitLabProvider struct {
	Run CmdRunner
}

func (p *GitLabProvider) runner() CmdRunner {
	if p != nil && p.Run != nil {
		return p.Run
	}
	return defaultCmdRunner
}

func (p *GitLabProvider) Kind() string { return "gitlab" }

func (p *GitLabProvider) ViewCurrent(ctx context.Context, dir string) (*ChangeRequestSnapshot, error) {
	return p.viewArgs(ctx, dir, "mr", "view", "-F", "json")
}

func (p *GitLabProvider) View(ctx context.Context, dir string, number int) (*ChangeRequestSnapshot, error) {
	return p.viewArgs(ctx, dir, "mr", "view", fmt.Sprintf("%d", number), "-F", "json")
}

func (p *GitLabProvider) viewArgs(ctx context.Context, dir string, args ...string) (*ChangeRequestSnapshot, error) {
	repo, _ := DetectRepository(ctx, dir, p.runner())
	out, err := p.runner()(ctx, dir, "glab", args...)
	if err != nil {
		return nil, err
	}
	var mr struct {
		IID          int    `json:"iid"`
		Title        string `json:"title"`
		WebURL       string `json:"web_url"`
		State        string `json:"state"`
		Draft        bool   `json:"draft"`
		TargetBranch string `json:"target_branch"`
		SourceBranch string `json:"source_branch"`
		MergeStatus  string `json:"detailed_merge_status"`
	}
	if err := json.Unmarshal(out, &mr); err != nil {
		return nil, fmt.Errorf("parse glab mr json: %w", err)
	}
	st := StateOpen
	switch strings.ToLower(mr.State) {
	case "merged":
		st = StateMerged
	case "closed":
		st = StateClosed
	}
	mg := MergeUnk
	if mr.MergeStatus == "mergeable" {
		mg = Mergeable
	} else if strings.Contains(mr.MergeStatus, "conflict") {
		mg = Conflicting
	}
	return &ChangeRequestSnapshot{
		Ref:          ChangeRequestRef{Repository: repo, Number: mr.IID},
		URL:          mr.WebURL,
		Title:        mr.Title,
		State:        st,
		Draft:        mr.Draft,
		BaseBranch:   mr.TargetBranch,
		HeadBranch:   mr.SourceBranch,
		Mergeability: mg,
		ChecksRollup: ChecksNone,
		FetchedAt:    time.Now(),
	}, nil
}

func (p *GitLabProvider) ListOpen(ctx context.Context, dir string, limit int) ([]ChangeRequestSnapshot, error) {
	if limit <= 0 {
		limit = 20
	}
	repo, _ := DetectRepository(ctx, dir, p.runner())
	out, err := p.runner()(ctx, dir, "glab", "mr", "list", "-F", "json", "--per-page", fmt.Sprintf("%d", limit))
	if err != nil {
		return nil, err
	}
	var list []struct {
		IID          int    `json:"iid"`
		Title        string `json:"title"`
		WebURL       string `json:"web_url"`
		State        string `json:"state"`
		Draft        bool   `json:"draft"`
		TargetBranch string `json:"target_branch"`
		SourceBranch string `json:"source_branch"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, err
	}
	outSnaps := make([]ChangeRequestSnapshot, 0, len(list))
	for _, mr := range list {
		outSnaps = append(outSnaps, ChangeRequestSnapshot{
			Ref:          ChangeRequestRef{Repository: repo, Number: mr.IID},
			URL:          mr.WebURL,
			Title:        mr.Title,
			State:        StateOpen,
			Draft:        mr.Draft,
			BaseBranch:   mr.TargetBranch,
			HeadBranch:   mr.SourceBranch,
			ChecksRollup: ChecksNone,
			FetchedAt:    time.Now(),
		})
	}
	return outSnaps, nil
}

func (p *GitLabProvider) SetState(ctx context.Context, dir string, number int, action string) error {
	n := fmt.Sprintf("%d", number)
	switch action {
	case "ready":
		_, err := p.runner()(ctx, dir, "glab", "mr", "update", n, "--ready")
		return err
	case "draft":
		_, err := p.runner()(ctx, dir, "glab", "mr", "update", n, "--draft")
		return err
	case "close":
		_, err := p.runner()(ctx, dir, "glab", "mr", "close", n)
		return err
	case "reopen":
		_, err := p.runner()(ctx, dir, "glab", "mr", "reopen", n)
		return err
	default:
		return fmt.Errorf("forge: unsupported gitlab action %q", action)
	}
}

// SessionTracker tracks one session's bound PR/MR reference and caches its snapshot.
type SessionTracker struct {
	mu       sync.RWMutex
	provider Provider
	bound    *ChangeRequestRef
	snapshot *ChangeRequestSnapshot
}

// NewSessionTracker creates a tracker auto-selecting GitHub or GitLab from dir.
func NewSessionTracker(run CmdRunner) *SessionTracker {
	return &SessionTracker{provider: &GitHubProvider{Run: run}}
}

// ResolveProvider selects the matching provider (GitHub vs GitLab) for dir.
func (t *SessionTracker) ResolveProvider(ctx context.Context, dir string) Provider {
	t.mu.RLock()
	cur := t.provider
	t.mu.RUnlock()
	var runner CmdRunner
	if gp, ok := cur.(*GitHubProvider); ok {
		runner = gp.Run
	}
	if repo, ok := DetectRepository(ctx, dir, runner); ok && repo.Forge == "gitlab" {
		return &GitLabProvider{Run: runner}
	}
	if cur != nil {
		return cur
	}
	return &GitHubProvider{Run: runner}
}

// Bind associates the session with change request number (0 detects current branch PR/MR).
func (t *SessionTracker) Bind(ctx context.Context, dir string, number int) (*ChangeRequestSnapshot, error) {
	prov := t.ResolveProvider(ctx, dir)
	var snap *ChangeRequestSnapshot
	var err error
	if number > 0 {
		snap, err = prov.View(ctx, dir, number)
	} else {
		snap, err = prov.ViewCurrent(ctx, dir)
	}
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	refCopy := snap.Ref
	t.bound = &refCopy
	t.snapshot = snap
	t.provider = prov
	t.mu.Unlock()
	return snap, nil
}

// Refresh re-fetches the bound change request (or current branch PR if unbound).
func (t *SessionTracker) Refresh(ctx context.Context, dir string) (*ChangeRequestSnapshot, error) {
	t.mu.RLock()
	bound := t.bound
	t.mu.RUnlock()
	num := 0
	if bound != nil {
		num = bound.Number
	}
	return t.Bind(ctx, dir, num)
}

// Unbind detaches any associated PR/MR from the session.
func (t *SessionTracker) Unbind() {
	t.mu.Lock()
	t.bound = nil
	t.snapshot = nil
	t.mu.Unlock()
}

// Bound returns the cached binding and snapshot, if any.
func (t *SessionTracker) Bound() (*ChangeRequestRef, *ChangeRequestSnapshot) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.bound, t.snapshot
}
