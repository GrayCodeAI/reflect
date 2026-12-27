package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

var (
	missionFromTasks   bool
	missionTaskSession string
)

func init() {
	missionCmd.Flags().StringVar(&missionTaskSession, "task-session", "", "Load a snapshot of a saved task board for this directory (requires --from-tasks)")
	missionCmd.Flags().BoolVar(&missionFromTasks, "from-tasks", false, "Execute the validated task graph instead of LLM planning (tasks carrying declared_paths are pre-claimed like planner features)")
}

// Replay a private board. An autonomous run must not overwrite a conversation
// that may still be open in another process.
func missionTaskBoard(cwd, id string) (*tool.TaskStore, error) {
	if id == "" {
		return tool.GetTaskStore(), nil
	}
	if err := session.ValidateID(id); err != nil {
		return nil, err
	}
	saved, err := session.Load(id)
	if err != nil {
		return nil, err
	}
	here, err := os.Stat(cwd)
	if err != nil {
		return nil, err
	}
	original, err := os.Stat(saved.CWD)
	if saved.RemoteWorkspace != nil || err != nil || !os.SameFile(here, original) {
		return nil, fmt.Errorf("task session must belong to this local directory")
	}
	journal, err := eventlog.Rehydrate(saved.Events, nil)
	if err != nil {
		return nil, err
	}
	return tool.SessionTaskBoard(journal)
}

func missionPrompt(args []string) (string, error) {
	if missionFromTasks {
		if len(args) == 0 {
			return "Execute validated task graph", nil
		}
		return strings.Join(args, " "), nil
	}
	if len(args) != 1 {
		return "", fmt.Errorf("mission requires exactly one prompt unless --from-tasks is set")
	}
	return args[0], nil
}

func missionFeaturesFromTasks(store *tool.TaskStore, missionID string) ([]mission.Feature, [][]string, error) {
	schedule, err := store.GetSchedule()
	if err != nil {
		return nil, nil, err
	}
	if len(schedule.Waves) == 0 {
		return nil, nil, fmt.Errorf("task graph is empty. Use --task-session ID to select a saved board")
	}

	features := make([]mission.Feature, 0, len(schedule.Waves))
	for _, wave := range schedule.Waves {
		for _, id := range wave {
			task, ok := store.Get(id)
			if !ok {
				return nil, nil, fmt.Errorf("scheduled task %q not found", id)
			}
			status := mission.FeaturePending
			if task.Status == tool.TaskStatusCompleted {
				status = mission.FeatureCompleted
			}
			expected := strings.TrimSpace(task.Description)
			if expected == "" {
				expected = task.Subject
			}
			features = append(features, mission.Feature{
				ID:               task.ID,
				Description:      task.Subject,
				ExpectedBehavior: expected,
				Branch:           fmt.Sprintf("reflect-mission/%s/%s", missionID, task.ID),
				Status:           status,
				// Declared paths come from the task's metadata
				// (TaskCreate declared_paths or metadata.declared_paths);
				// nil keeps the legacy no-pre-claim behaviour.
				DeclaredPaths: task.DeclaredPaths(),
			})
		}
	}
	return features, schedule.Waves, nil
}

func graphTrackingWorker(store *tool.TaskStore, worker mission.WorkerFunc) mission.WorkerFunc {
	return func(ctx context.Context, feature *mission.Feature, missionDir string, cfg mission.Config) (*mission.Handoff, error) {
		store.Update(feature.ID, func(task *tool.Task) {
			task.Status = tool.TaskStatusInProgress
			if task.Owner == "" {
				task.Owner = "mission"
			}
			if task.Metadata == nil {
				task.Metadata = map[string]any{}
			}
			task.Metadata["graph_dispatch_started_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		})

		handoff, err := worker(ctx, feature, missionDir, cfg)
		store.Update(feature.ID, func(task *tool.Task) {
			if task.Metadata == nil {
				task.Metadata = map[string]any{}
			}
			task.Metadata["graph_dispatch_finished_at"] = time.Now().UTC().Format(time.RFC3339Nano)
			if err != nil {
				task.Status = tool.TaskStatusPending
				task.Metadata["graph_dispatch_error"] = err.Error()
				return
			}
			if !cfg.EnableVerifyPhase {
				task.Status = tool.TaskStatusCompleted
			}
			delete(task.Metadata, "graph_dispatch_error")
			if handoff != nil {
				task.Metadata["graph_dispatch_summary"] = handoff.Summary
				task.Metadata["graph_dispatch_tests_passed"] = handoff.TestsPassed
				if handoff.CommitID != "" {
					task.Metadata["graph_dispatch_commit"] = handoff.CommitID
				}
			}
		})
		return handoff, err
	}
}
