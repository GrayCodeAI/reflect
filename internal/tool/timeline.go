package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

const (
	timelineMaxTrees = 12
	timelineMaxTasks = 200
)

// TimelineStatus represents valid lifecycle states for a Timeline task node.
type TimelineStatus string

const (
	TimelinePending TimelineStatus = "pending"
	TimelineActive  TimelineStatus = "active"
	TimelinePaused  TimelineStatus = "paused"
	TimelineBlocked TimelineStatus = "blocked"
	TimelineDone    TimelineStatus = "done"
	TimelineRetired TimelineStatus = "retired"
)

// TimelineTask represents one node in a hierarchical progress tree.
type TimelineTask struct {
	ID          string         `json:"id"`
	Parent      string         `json:"parent,omitempty"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	Status      TimelineStatus `json:"status"`
	DoneUnits   float64        `json:"done_units"`
	TotalUnits  float64        `json:"total_units"`
	TimeShare   float64        `json:"time_share"`
	Mode        string         `json:"mode"` // "serial" | "parallel"
	Note        string         `json:"note,omitempty"`
	Priority    string         `json:"priority,omitempty"` // "", "P0", "P1", "P2", "P3"
	UpdatedAt   time.Time      `json:"updated_at"`
}

// TimelineTaskPatch expresses an atomic create or update for a TimelineTask.
type TimelineTaskPatch struct {
	ID          string          `json:"id"`
	Parent      *string         `json:"parent,omitempty"`
	Title       string          `json:"title,omitempty"`
	Description *string         `json:"description,omitempty"`
	Status      *TimelineStatus `json:"status,omitempty"`
	Done        *[2]float64     `json:"done,omitempty"`
	TimeShare   *float64        `json:"time_share,omitempty"`
	Mode        string          `json:"mode,omitempty"`
	Note        string          `json:"note,omitempty"`
	Subtree     bool            `json:"subtree,omitempty"`
}

// TimelineProgressBreakdown holds weighted completion fractions across leaf categories.
type TimelineProgressBreakdown struct {
	Progress      float64 `json:"progress"`
	DoneShare     float64 `json:"done_share"`
	ActiveShare   float64 `json:"active_share"`
	PendingShare  float64 `json:"pending_share"`
	BlockedShare  float64 `json:"blocked_share"`
	ActiveLeaves  int     `json:"active_leaves"`
	DoneLeaves    int     `json:"done_leaves"`
	PendingLeaves int     `json:"pending_leaves"`
	BlockedLeaves int     `json:"blocked_leaves"`
}

// TimelineTree groups a named goal's task hierarchy.
type TimelineTree struct {
	ID          string                    `json:"id"`
	Title       string                    `json:"title"`
	Description string                    `json:"description,omitempty"`
	Tasks       []TimelineTask            `json:"tasks"`
	Summary     TimelineProgressBreakdown `json:"summary"`
	CreatedAt   time.Time                 `json:"created_at"`
}

// TimelineSnapshot is the read-only state returned by TimelineStore.
type TimelineSnapshot struct {
	ActiveTreeID string         `json:"active_tree_id,omitempty"`
	Trees        []TimelineTree `json:"trees"`
}

// TimelineStore manages hierarchical task trees and atomic patches for a session.
// Ported from DeepSeek-Harness experimental/timeline.
type TimelineStore struct {
	mu         sync.RWMutex
	nextTreeID int
	activeID   string
	trees      map[string]*TimelineTree
	order      []string
}

// NewTimelineStore creates an empty TimelineStore.
func NewTimelineStore() *TimelineStore {
	return &TimelineStore{trees: make(map[string]*TimelineTree)}
}

// StartTree starts and selects a new goal tree.
func (s *TimelineStore) StartTree(title, description string) (TimelineSnapshot, error) {
	title = strings.TrimSpace(title)
	if title == "" || len([]rune(title)) > 120 {
		return TimelineSnapshot{}, fmt.Errorf("timeline: title must be 1..120 chars")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.order) >= timelineMaxTrees {
		return TimelineSnapshot{}, fmt.Errorf("timeline: at most %d trees allowed", timelineMaxTrees)
	}
	s.nextTreeID++
	id := fmt.Sprintf("tree-%d", s.nextTreeID)
	s.trees[id] = &TimelineTree{
		ID:          id,
		Title:       title,
		Description: strings.TrimSpace(description),
		CreatedAt:   time.Now(),
	}
	s.order = append(s.order, id)
	s.activeID = id
	return s.snapshotLocked(), nil
}

// SelectTree activates an existing tree by ID.
func (s *TimelineStore) SelectTree(id string) (TimelineSnapshot, error) {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.trees[id]; !ok {
		return TimelineSnapshot{}, fmt.Errorf("timeline: unknown tree %q", id)
	}
	s.activeID = id
	return s.snapshotLocked(), nil
}

const maxTimelinePatchBatch = 1024

// PatchTasks atomically validates and applies task creations/updates to the
// active tree, rejecting cycles, unknown parents, or unexplained status changes.
func (s *TimelineStore) PatchTasks(treeID string, patches []TimelineTaskPatch) (TimelineSnapshot, error) {
	if len(patches) == 0 {
		return TimelineSnapshot{}, fmt.Errorf("timeline: patches must not be empty")
	}
	if len(patches) > maxTimelinePatchBatch {
		return TimelineSnapshot{}, fmt.Errorf("timeline: too many patches (%d > %d)", len(patches), maxTimelinePatchBatch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.TrimSpace(treeID) == "" {
		treeID = s.activeID
	}
	tree, ok := s.trees[treeID]
	if !ok {
		return TimelineSnapshot{}, fmt.Errorf("timeline: no active or matching tree %q; call start_tree first", treeID)
	}

	// Work on a detached copy so failed validation mutates nothing.
	byID := make(map[string]TimelineTask, len(tree.Tasks))
	taskOrder := make([]string, 0, len(tree.Tasks))
	for _, tk := range tree.Tasks {
		byID[tk.ID] = tk
		taskOrder = append(taskOrder, tk.ID)
	}

	seenBatch := make(map[string]bool, len(patches))
	now := time.Now()
	for _, p := range patches {
		id := strings.TrimSpace(p.ID)
		if id == "" || len([]rune(id)) > 80 {
			return TimelineSnapshot{}, fmt.Errorf("timeline: task id must be 1..80 chars")
		}
		if seenBatch[id] {
			return TimelineSnapshot{}, fmt.Errorf("timeline: duplicate task %q in patch batch", id)
		}
		seenBatch[id] = true

		if p.Subtree && (p.Status == nil || *p.Status != TimelineRetired) {
			return TimelineSnapshot{}, fmt.Errorf("timeline: subtree=true requires status=\"retired\" and a note")
		}
		before, exists := byID[id]
		if exists {
			if (p.Status != nil || p.Done != nil || p.Parent != nil || p.TimeShare != nil) && strings.TrimSpace(p.Note) == "" {
				return TimelineSnapshot{}, fmt.Errorf("timeline: task %q edit requires a non-empty note", id)
			}
			if before.Status == TimelineRetired && p.Status == nil {
				return TimelineSnapshot{}, fmt.Errorf("timeline: restoring retired task %q requires an explicit status", id)
			}
		} else {
			if strings.TrimSpace(p.Title) == "" {
				return TimelineSnapshot{}, fmt.Errorf("timeline: new task %q requires title", id)
			}
			before = TimelineTask{
				ID:         id,
				Status:     TimelinePending,
				DoneUnits:  0,
				TotalUnits: 1,
				TimeShare:  1,
				Mode:       "serial",
			}
			taskOrder = append(taskOrder, id)
		}

		if p.Parent != nil {
			before.Parent = strings.TrimSpace(*p.Parent)
		}
		if strings.TrimSpace(p.Title) != "" {
			before.Title = strings.TrimSpace(p.Title)
		}
		if p.Description != nil {
			before.Description = strings.TrimSpace(*p.Description)
		}
		if p.TimeShare != nil {
			if *p.TimeShare <= 0 {
				return TimelineSnapshot{}, fmt.Errorf("timeline: task %q time_share must be > 0", id)
			}
			before.TimeShare = *p.TimeShare
		}
		if p.Mode != "" {
			if p.Mode != "serial" && p.Mode != "parallel" {
				return TimelineSnapshot{}, fmt.Errorf("timeline: invalid mode %q", p.Mode)
			}
			before.Mode = p.Mode
		}
		if p.Done != nil {
			if p.Done[1] <= 0 || p.Done[0] < 0 || p.Done[0] > p.Done[1] {
				return TimelineSnapshot{}, fmt.Errorf("timeline: task %q invalid done %v", id, *p.Done)
			}
			before.DoneUnits, before.TotalUnits = p.Done[0], p.Done[1]
			if p.Status == nil {
				switch {
				case before.DoneUnits == before.TotalUnits:
					before.Status = TimelineDone
				case before.DoneUnits > 0:
					before.Status = TimelineActive
				default:
					before.Status = TimelinePending
				}
			}
		}
		if p.Status != nil {
			if !validTimelineStatus(*p.Status) {
				return TimelineSnapshot{}, fmt.Errorf("timeline: invalid status %q", *p.Status)
			}
			if (*p.Status == TimelineBlocked || *p.Status == TimelinePaused || *p.Status == TimelineRetired) && strings.TrimSpace(p.Note) == "" && (!exists || before.Status != *p.Status) {
				return TimelineSnapshot{}, fmt.Errorf("timeline: transitioning task %q to %q requires a note", id, *p.Status)
			}
			before.Status = *p.Status
		}
		if before.Status == TimelinePending && before.DoneUnits > 0 {
			return TimelineSnapshot{}, fmt.Errorf("timeline: pending task %q cannot have completed units", id)
		}
		if before.Status == TimelineDone {
			before.DoneUnits = before.TotalUnits
		}
		if strings.TrimSpace(p.Note) != "" {
			before.Note = strings.TrimSpace(p.Note)
		}
		before.UpdatedAt = now
		byID[id] = before
	}

	if len(byID) > timelineMaxTasks {
		return TimelineSnapshot{}, fmt.Errorf("timeline: at most %d tasks per tree", timelineMaxTasks)
	}

	// Propagate subtree=true retirements to descendants.
	for _, p := range patches {
		if p.Subtree {
			retireDescendants(byID, strings.TrimSpace(p.ID), strings.TrimSpace(p.Note), now)
		}
	}

	// Verify parent references and detect cycles cleanly.
	for id := range byID {
		visited := map[string]bool{id: true}
		cur := byID[id].Parent
		for cur != "" {
			if visited[cur] {
				return TimelineSnapshot{}, fmt.Errorf("timeline: task tree contains a cycle involving %q", cur)
			}
			visited[cur] = true
			parentTask, exists := byID[cur]
			if !exists {
				return TimelineSnapshot{}, fmt.Errorf("timeline: unknown parent %q referenced by %q", cur, id)
			}
			cur = parentTask.Parent
		}
	}

	updated := make([]TimelineTask, 0, len(taskOrder))
	for _, id := range taskOrder {
		updated = append(updated, byID[id])
	}
	tree.Tasks = updated
	tree.Summary = computeTreeProgress(updated)
	return s.snapshotLocked(), nil
}

// SetPriority sets or clears a priority (P0..P3) on a task.
func (s *TimelineStore) SetPriority(treeID, taskID, priority string) (TimelineSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(treeID) == "" {
		treeID = s.activeID
	}
	tree, ok := s.trees[treeID]
	if !ok {
		return TimelineSnapshot{}, fmt.Errorf("timeline: unknown tree %q", treeID)
	}
	switch priority {
	case "", "P0", "P1", "P2", "P3":
	default:
		return TimelineSnapshot{}, fmt.Errorf("timeline: invalid priority %q (want P0, P1, P2, P3, or empty)", priority)
	}
	for i := range tree.Tasks {
		if tree.Tasks[i].ID == taskID {
			tree.Tasks[i].Priority = priority
			return s.snapshotLocked(), nil
		}
	}
	return TimelineSnapshot{}, fmt.Errorf("timeline: unknown task %q", taskID)
}

// Snapshot returns a copy of all trees and weighted progress rollups.
func (s *TimelineStore) Snapshot() TimelineSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

func (s *TimelineStore) snapshotLocked() TimelineSnapshot {
	trees := make([]TimelineTree, 0, len(s.order))
	for _, id := range s.order {
		src := s.trees[id]
		cp := *src
		cp.Tasks = append([]TimelineTask(nil), src.Tasks...)
		trees = append(trees, cp)
	}
	return TimelineSnapshot{ActiveTreeID: s.activeID, Trees: trees}
}

func validTimelineStatus(st TimelineStatus) bool {
	switch st {
	case TimelinePending, TimelineActive, TimelinePaused, TimelineBlocked, TimelineDone, TimelineRetired:
		return true
	default:
		return false
	}
}

func retireDescendants(byID map[string]TimelineTask, rootID, note string, now time.Time) {
	queue := []string{rootID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for id, tk := range byID {
			if tk.Parent == cur {
				if tk.Status != TimelineRetired {
					tk.Status = TimelineRetired
					tk.Note = note
					tk.UpdatedAt = now
					byID[id] = tk
				}
				queue = append(queue, id)
			}
		}
	}
}

func computeTreeProgress(tasks []TimelineTask) TimelineProgressBreakdown {
	var b TimelineProgressBreakdown
	var totalWeight, doneWeight, activeWeight, pendingWeight, blockedWeight float64
	hasChild := make(map[string]bool)
	for _, tk := range tasks {
		if tk.Parent != "" && tk.Status != TimelineRetired {
			hasChild[tk.Parent] = true
		}
	}
	for _, tk := range tasks {
		if tk.Status == TimelineRetired || hasChild[tk.ID] {
			continue
		}
		w := tk.TimeShare
		if w <= 0 {
			w = 1
		}
		totalWeight += w
		frac := 0.0
		if tk.TotalUnits > 0 {
			frac = math.Min(1.0, math.Max(0.0, tk.DoneUnits/tk.TotalUnits))
		}
		switch tk.Status {
		case TimelineDone:
			doneWeight += w
			b.DoneLeaves++
		case TimelineBlocked, TimelinePaused:
			doneWeight += w * frac
			blockedWeight += w * (1 - frac)
			b.BlockedLeaves++
		case TimelineActive:
			doneWeight += w * frac
			activeWeight += w * (1 - frac)
			b.ActiveLeaves++
		default:
			doneWeight += w * frac
			pendingWeight += w * (1 - frac)
			b.PendingLeaves++
		}
	}
	if totalWeight > 0 {
		b.Progress = doneWeight / totalWeight
		b.DoneShare = doneWeight / totalWeight
		b.ActiveShare = activeWeight / totalWeight
		b.PendingShare = pendingWeight / totalWeight
		b.BlockedShare = blockedWeight / totalWeight
	}
	return b
}

// TimelineInput defines the model-facing JSON payload for TimelineTool.
type TimelineInput struct {
	Action      string              `json:"action"`
	TreeID      string              `json:"tree_id,omitempty"`
	Title       string              `json:"title,omitempty"`
	Description string              `json:"description,omitempty"`
	Patches     []TimelineTaskPatch `json:"patches,omitempty"`
	TaskID      string              `json:"task_id,omitempty"`
	Priority    string              `json:"priority,omitempty"`
}

// TimelineTool exposes hierarchical task tree progress tracking to the agent.
type TimelineTool struct{}

func (TimelineTool) Name() string { return "Timeline" }
func (TimelineTool) Aliases() []string {
	return []string{"timeline", "timeline_tree", "timeline_tasks"}
}
func (TimelineTool) RiskLevel() string { return "low" }
func (TimelineTool) Description() string {
	return "Manage weighted hierarchical goal task trees with cycle validation and progress rollups (actions: start_tree, select_tree, patch_tasks, set_priority, get_state)."
}

func (TimelineTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action":      {Type: "string", Enum: []interface{}{"start_tree", "select_tree", "patch_tasks", "set_priority", "get_state"}, Description: "Operation to perform"},
			"tree_id":     {Type: "string", Description: "Target tree ID (defaults to active tree)"},
			"title":       {Type: "string", Description: "Short goal title for start_tree"},
			"description": {Type: "string", Description: "Optional tree description"},
			"patches": {
				Type:        "array",
				Description: "Atomic batch of task creations/updates for patch_tasks",
				Items: &SchemaProperty{
					Type: "object",
					Properties: map[string]SchemaProperty{
						"id":         {Type: "string"},
						"parent":     {Type: "string"},
						"title":      {Type: "string"},
						"status":     {Type: "string"},
						"note":       {Type: "string"},
						"time_share": {Type: "number"},
						"mode":       {Type: "string"},
						"subtree":    {Type: "boolean"},
					},
					Required: []string{"id"},
				},
			},
			"task_id":  {Type: "string", Description: "Task ID for set_priority"},
			"priority": {Type: "string", Description: "P0, P1, P2, P3, or empty"},
		},
		Required: []string{"action"},
	}
}

func (t TimelineTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (TimelineTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[TimelineInput]("Timeline", input)
	if err != nil {
		return "", err
	}
	tc := GetToolContext(ctx)
	var store *TimelineStore
	if tc != nil && tc.Timeline != nil {
		store = tc.Timeline()
	}
	if store == nil {
		return "", fmt.Errorf("timeline store is unavailable in this context")
	}

	var snap TimelineSnapshot
	switch p.Action {
	case "start_tree":
		snap, err = store.StartTree(p.Title, p.Description)
	case "select_tree":
		snap, err = store.SelectTree(p.TreeID)
	case "patch_tasks":
		snap, err = store.PatchTasks(p.TreeID, p.Patches)
	case "set_priority":
		snap, err = store.SetPriority(p.TreeID, p.TaskID, p.Priority)
	case "get_state":
		snap = store.Snapshot()
	default:
		return "", fmt.Errorf("timeline: unsupported action %q", p.Action)
	}
	if err != nil {
		return "", err
	}
	raw, _ := json.MarshalIndent(snap, "", "  ")
	return string(raw), nil
}
