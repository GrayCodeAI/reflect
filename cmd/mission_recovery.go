package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/installtxn"
	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// Deliberately omit prompts, tool output and check commands from the index.
type missionEntry struct {
	ID        string         `json:"id"`
	Status    mission.Status `json:"status"`
	Active    bool           `json:"active"`
	Started   time.Time      `json:"started_at"`
	Features  int            `json:"features"`
	Worktrees []string       `json:"worktrees"`
	Commit    string         `json:"commit,omitempty"`
}

func missionIndex(cwd string) ([]missionEntry, error) {
	here, err := os.Stat(cwd)
	if err != nil {
		return nil, err
	}
	rows := make([]missionEntry, 0)
	dirs, err := os.ReadDir(filepath.Join(storage.StateDir(), "missions"))
	if errors.Is(err, os.ErrNotExist) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	for _, dir := range dirs {
		if !dir.IsDir() || !mission.ValidMissionID(dir.Name()) {
			continue
		}
		m, err := readMission(dir.Name(), false)
		if err != nil {
			continue
		}
		source, err := os.Stat(m.Config.RepoDir)
		if err != nil || !os.SameFile(here, source) {
			continue
		}
		row := missionEntry{ID: m.ID, Status: m.Status, Active: m.Open, Started: m.StartedAt, Features: len(m.Features), Commit: m.ReviewCommit(), Worktrees: []string{}}
		for _, f := range m.Features {
			if w, ok := m.Active[f.ID]; ok {
				row.Worktrees = append(row.Worktrees, w.RepoPath)
			}
			for _, a := range f.Attempts {
				if a.RepoPath != "" {
					row.Worktrees = append(row.Worktrees, a.RepoPath)
				}
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Started.After(rows[j].Started) })
	return rows, nil
}

var missionListCmd = &cobra.Command{
	Use: "list", Short: "Find running, interrupted and finished missions for this directory", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		rows, err := missionIndex(".")
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		asJSON, _ := cmd.Flags().GetBool("json")
		if asJSON {
			return json.NewEncoder(out).Encode(rows)
		}
		if len(rows) == 0 {
			_, _ = fmt.Fprintln(out, "No saved missions in this directory.")
			return nil
		}
		for _, r := range rows {
			_, _ = fmt.Fprintf(out, "%s  %-12s %s  %d features\n", r.ID, r.Status, r.Started.Local().Format("2006-01-02 15:04"), r.Features)
			for _, path := range r.Worktrees {
				_, _ = fmt.Fprintf(out, "  Worktree: %s\n", verifyloop.Redact(path))
			}
		}
		_, _ = fmt.Fprintln(out, "Inspect a run with reflect mission lineage ID")
		return nil
	},
}

type missionRecheck struct {
	Started time.Time `json:"started_at"`
	Commit  string    `json:"commit"`
	Status  string    `json:"status"`
	Detail  string    `json:"detail,omitempty"`
}

func (r missionRecheck) save(path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return installtxn.WriteFileAtomically(path, data, 0o600)
}

func recheckDir(id string) string {
	return filepath.Join(storage.StateDir(), "missions", id, "rechecks")
}

func recheckHistory(id string) (string, error) {
	dir := recheckDir(id)
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, file := range files {
		if !file.Type().IsRegular() || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return "", err
		}
		var r missionRecheck
		if err := json.Unmarshal(data, &r); err != nil {
			return "", err
		}
		if b.Len() == 0 {
			b.WriteString("\n## Independent rechecks\n\n")
		}
		_, _ = fmt.Fprintf(&b, "- %s · %s · %s %s\n", r.Started.Format(time.RFC3339), r.Commit, r.Status, r.Detail)
	}
	return verifyloop.Redact(b.String()), nil
}

var missionRecheckCmd = &cobra.Command{
	Use: "recheck <mission-id>", Short: "Run an explicit check on a saved commit without restarting workers",
	Args: cobra.ExactArgs(1), RunE: runMissionRecheck,
}

func runMissionRecheck(cmd *cobra.Command, args []string) error {
	command, _ := cmd.Flags().GetString("verify-command")
	if strings.TrimSpace(command) == "" {
		return errors.New("provide a fresh --verify-command to check the saved commit")
	}
	ctx, stop := interruptible(cmd.Context())
	defer stop()
	m, err := readMission(args[0], false)
	if err != nil {
		return err
	}
	if m.Open {
		return errors.New("mission is still running")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if engine.ProjectTrust(cwd).Blocked {
		return errors.New("review and trust this project before running verification commands")
	}
	feature, _ := cmd.Flags().GetString("feature")
	attempt, _ := cmd.Flags().GetInt("attempt")
	if cmd.Flags().Changed("attempt") && attempt < 1 {
		return errors.New("attempts start at 1")
	}
	var base, commit string
	if cmd.Flags().Changed("recovery") {
		selected, _ := cmd.Flags().GetString("recovery")
		var d mission.Draft
		d, err = m.RecoveryTarget(cwd, selected)
		base, commit = d.Base, d.Commit
	} else {
		base, commit, err = m.ReviewTarget(cwd, feature, attempt)
	}
	if err != nil {
		return err
	}
	if commit == base && feature != "" {
		return errors.New("no new commit for this selection. Check the worktree listed by mission lineage")
	}
	r := missionRecheck{Started: time.Now().UTC(), Commit: commit, Status: "unknown"}
	dir := recheckDir(m.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("%d-%s.json", r.Started.UnixNano(), uuid.NewString()))
	// Leave an unknown outcome after an abrupt stop. Never replay commands.
	if err := r.save(path); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Checking %s\n", commit)
	passed, detail, runErr := missionRunVerifyCommand(ctx, command, cwd, &mission.Feature{ID: "recheck"}, &mission.Handoff{CommitID: commit})
	r.Status = "failed"
	if ctx.Err() != nil {
		r.Status = "interrupted"
		runErr = ctx.Err()
	} else if passed && runErr == nil {
		r.Status = "passed"
	}
	if runErr != nil {
		detail = runErr.Error()
	}
	r.Detail = verifyloop.Snippet(detail, 1200)
	saveErr := r.save(path)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Recheck %s · %s\n", r.Status, r.Detail)
	if interrupted := interruptedBy(ctx); interrupted != nil {
		return interrupted
	}
	if !passed && runErr == nil {
		runErr = errors.New("recheck failed")
	}
	return errors.Join(runErr, saveErr)
}

func init() {
	missionListCmd.Flags().Bool("json", false, "Print local mission summaries as JSON")
	missionRecheckCmd.Flags().String("verify-command", "", "Explicit command to run in a temporary checkout")
	missionRecheckCmd.Flags().String("feature", "", "Select a saved feature commit")
	missionRecheckCmd.Flags().Int("attempt", 0, "Select a numbered attempt for this feature")
	missionRecheckCmd.Flags().String("recovery", "", "Select an exact saved recovery commit")
	missionRecheckCmd.MarkFlagsMutuallyExclusive("recovery", "feature")
	missionRecheckCmd.MarkFlagsMutuallyExclusive("recovery", "attempt")
	missionCmd.AddCommand(missionListCmd, missionRecheckCmd)
}
