package evalloop

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/GrayCodeAI/reflect/internal/atif"
)

// GateResult is one named pass/fail gate inside a Score.
type GateResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// Score is the outcome of scoring one trajectory: a numeric score plus
// per-gate results. Passed is the overall verdict.
type Score struct {
	Score  float64      `json:"score"`
	Passed bool         `json:"passed"`
	Detail string       `json:"detail,omitempty"`
	Gates  []GateResult `json:"gates"`
}

// ScoredInput is everything a Scorer may inspect: the ATIF trajectory, the
// trial record, the case (nil for ungraded prompts), and the recorded
// artifact source bytes. Scorers must not run an agent.
type ScoredInput struct {
	Trajectory   atif.Trajectory
	Trial        Trial
	Case         *Case
	Source       []byte
	ArtifactPath string
}

// Scorer grades a recorded trajectory/artifacts to a score plus gates:
// fn(trajectory) -> score+gates. It never invokes a model.
type Scorer func(ctx context.Context, in ScoredInput) (Score, error)

// VerifierScorer grades the recorded artifact source with the case's
// host-side verifier (Grade). Nil-case (ad-hoc prompt) inputs score 0 with
// a single failing "ungraded" gate rather than an error, so prompt trials
// keep their "completed" status.
func VerifierScorer(ctx context.Context, in ScoredInput) (Score, error) {
	if in.Case == nil {
		return Score{Gates: []GateResult{{Name: "verifier", Passed: false, Detail: "ungraded prompt trial"}}}, nil
	}
	if len(in.Source) == 0 {
		return Score{}, fmt.Errorf("evalloop: no recorded artifact source to grade")
	}
	passed, detail, err := Grade(ctx, in.Source, in.Case.Function, in.Case.Inputs, in.Case.Expected)
	if err != nil {
		return Score{}, err
	}
	score := 0.0
	if passed {
		score = 1
	}
	return Score{
		Score: score, Passed: passed, Detail: detail,
		Gates: []GateResult{{Name: "verifier", Passed: passed, Detail: detail}},
	}, nil
}

// DefaultScorer is the scorer RunTrial and RegradeTrial use unless a caller
// supplies its own.
var DefaultScorer Scorer = VerifierScorer

// VerifierResult is the on-disk verifier verdict for one trial
// (verifier-result.json), written at trial time and rewritten by regrade.
type VerifierResult struct {
	Task            string       `json:"task"`
	Status          string       `json:"status"` // passed | failed | error | completed | ungraded
	Passed          bool         `json:"passed"`
	Score           float64      `json:"score"`
	Detail          string       `json:"detail,omitempty"`
	Gates           []GateResult `json:"gates,omitempty"`
	GradeDuration   string       `json:"grade_duration,omitempty"`
	ArtifactSHA256  string       `json:"artifact_sha256,omitempty"`
	ArtifactChanged bool         `json:"artifact_changed,omitempty"`
	Regraded        bool         `json:"regraded,omitempty"`
	RecordedAt      time.Time    `json:"recorded_at"`
}

func artifactSHA256(src []byte) string {
	if len(src) == 0 {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(src))
}

func verifierResultFromScore(task string, score Score, duration time.Duration, src []byte, regraded bool) VerifierResult {
	status := "completed"
	switch {
	case score.Passed:
		status = "passed"
	case score.Gates != nil && len(score.Gates) > 0 && score.Gates[0].Detail == "ungraded prompt trial":
		status = "ungraded"
	default:
		status = "failed"
	}
	return VerifierResult{
		Task: task, Status: status, Passed: score.Passed, Score: score.Score,
		Detail: score.Detail, Gates: score.Gates,
		GradeDuration: duration.String(), ArtifactSHA256: artifactSHA256(src),
		Regraded: regraded, RecordedAt: time.Now().UTC(),
	}
}
