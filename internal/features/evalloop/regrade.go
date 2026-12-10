package evalloop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/atif"
)

// RegradeTrial re-runs the verifier/grader on the recorded artifacts of an
// existing trial WITHOUT invoking an agent (Harbor-style regrade). It reads
// case.json + artifacts/<file> (falling back to the legacy <file>.txt),
// grades with DefaultScorer, rewrites verifier-result.json with
// Regraded=true, and updates result.json in place. A tampered artifact
// grades on its current bytes: a broken solution flips passed -> failed,
// and ArtifactChanged records that the bytes differ from trial time.
func RegradeTrial(ctx context.Context, trialDir string) (Trial, error) {
	dir, err := filepath.Abs(trialDir)
	if err != nil {
		return Trial{}, err
	}
	caseData, err := os.ReadFile(filepath.Join(dir, "case.json"))
	if err != nil {
		return Trial{}, fmt.Errorf("regrade: read recorded case: %w", err)
	}
	c, err := decodeCase(caseData)
	if err != nil {
		return Trial{}, fmt.Errorf("regrade: recorded case: %w", err)
	}
	if err := c.validate(); err != nil {
		return Trial{}, fmt.Errorf("regrade: recorded case: %w", err)
	}

	var trial Trial
	if data, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
		if err := json.Unmarshal(data, &trial); err != nil {
			return Trial{}, fmt.Errorf("regrade: decode result.json: %w", err)
		}
	} else {
		trial = Trial{Task: c.ID, TaskHash: c.Digest()}
	}

	sourcePath := filepath.Join(dir, "artifacts", c.File)
	source, err := os.ReadFile(sourcePath)
	if err != nil {
		legacy := filepath.Join(dir, c.File+".txt")
		source, err = os.ReadFile(legacy)
		if err != nil {
			return trial, fmt.Errorf("regrade: read recorded artifact: %w", err)
		}
		sourcePath = legacy
	}

	// Previous artifact hash (trial time) for change detection.
	var prevHash string
	if data, err := os.ReadFile(filepath.Join(dir, "verifier-result.json")); err == nil {
		var prev VerifierResult
		if json.Unmarshal(data, &prev) == nil {
			prevHash = prev.ArtifactSHA256
		}
	}
	if prevHash == "" {
		prevHash = trial.ArtifactSHA256
	}

	var traj atif.Trajectory
	if data, err := os.ReadFile(filepath.Join(dir, "trajectory.json")); err == nil {
		if parsed, perr := atif.Parse(data); perr == nil {
			traj = parsed
		}
	}

	start := time.Now()
	score, err := DefaultScorer(ctx, ScoredInput{
		Trajectory: traj, Trial: trial, Case: &c, Source: source, ArtifactPath: sourcePath,
	})
	if err != nil {
		return trial, fmt.Errorf("regrade: %w", err)
	}
	dur := time.Since(start)

	verifier := verifierResultFromScore(c.ID, score, dur, source, true)
	verifier.ArtifactChanged = prevHash != "" && prevHash != verifier.ArtifactSHA256

	trial.Score, trial.Gates = score.Score, score.Gates
	trial.GradeDuration = dur.String()
	trial.ArtifactSHA256 = verifier.ArtifactSHA256
	trial.Detail = score.Detail
	trial.Status = verifier.Status
	if trial.ArtifactsDir == "" {
		trial.ArtifactsDir = filepath.Join(dir, "artifacts")
	}
	trial.VerifierPath = filepath.Join(dir, "verifier-result.json")

	if err := SaveJSON(trial.VerifierPath, verifier); err != nil {
		return trial, err
	}
	if err := SaveJSON(filepath.Join(dir, "result.json"), trial); err != nil {
		return trial, err
	}
	return trial, nil
}
