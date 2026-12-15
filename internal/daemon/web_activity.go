package daemon

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/jobs"
	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/schedule"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

type sessionJob struct {
	ID        jobs.ID     `json:"id"`
	Label     string      `json:"label"`
	Status    jobs.Status `json:"status"`
	StartedAt time.Time   `json:"started_at"`
}

func (s *Server) browserSessionActivity(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session ID"})
		return
	}
	record, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}
	var events []eventlog.Event
	var live *liveActivityJournal
	active, _ := s.browserJournals.Load(id)
	if value, ok := active.(liveActivityJournal); ok && value.journal != nil {
		live = &value
		events = value.journal.Snapshot()
	} else if len(record.Events) > 0 {
		events, err = eventlog.DecodeWire(record.Events)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "unreadable session journal"})
			return
		}
	} else if slices.ContainsFunc(record.Messages, func(m session.Message) bool { return len(m.ToolUse) > 0 }) {
		journal := eventlog.New(nil)
		engine.SeedJournalMessages(journal, session.ToRuntimeMessages(record.Messages))
		events = journal.Snapshot()
		// Legacy messages have no recorded event times.
		for i := range events {
			events[i].At = time.Time{}
		}
	}
	var goals []string
	for _, event := range events {
		if fact, ok := event.Data.(eventlog.GoalChangeFact); ok {
			if fact.Removed {
				goals = slices.DeleteFunc(goals, func(goal string) bool { return goal == fact.Goal })
			} else if fact.Added && fact.Goal != "" && !slices.Contains(goals, fact.Goal) {
				goals = append(goals, fact.Goal)
			}
		}
	}
	board, err := tool.ProjectTeamTasks(events)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "invalid shared task board"})
		return
	}
	type taskSummary struct {
		ID      string          `json:"id"`
		Subject string          `json:"subject"`
		Status  tool.TaskStatus `json:"status"`
		Owner   string          `json:"owner,omitempty"`
	}
	tasks := make([]taskSummary, 0, len(board))
	for _, task := range board {
		tasks = append(tasks, taskSummary{task.ID, task.Subject, task.Status, task.Owner})
	}
	reminders := schedule.ActiveItems(events)
	var activeJobs []sessionJob
	for _, job := range tool.SessionJobsRegistry().List(id) {
		if job.OwnerSession == id {
			activeJobs = append(activeJobs, sessionJob{ID: job.ID, Label: job.Label, Status: job.Status, StartedAt: job.StartedAt})
		}
	}
	mockupPreviews := mockup.DefaultManager().List()
	children, _ := collectSessionChildren(r.Context(), id, record.CWD)
	writeJSON(w, http.StatusOK, struct {
		Tasks            []taskSummary           `json:"tasks"`
		Goals            []string                `json:"goals"`
		Reminders        []schedule.Item         `json:"reminders"`
		Jobs             []sessionJob            `json:"jobs"`
		Workflows        []*activityWorkflow     `json:"workflows"`
		MockupPreviews   []mockup.PreviewInfo    `json:"mockup_previews,omitempty"`
		Children         []ChildSessionSummary   `json:"children,omitempty"`
		ScheduleControls BrowserScheduleControls `json:"schedule_controls"`
	}{tasks, goals, reminders, activeJobs, projectWorkflowHistory(events, live), mockupPreviews, children, s.scheduleControls()})
}

// BrowserScheduleControls is resolved from the selected schedule tool bindings.
type BrowserScheduleControls struct {
	Create bool `json:"create"`
	Remove bool `json:"remove"`
}

func (s *Server) scheduleControls() BrowserScheduleControls {
	if s.browserSchedules != nil {
		return s.browserSchedules()
	}
	return BrowserScheduleControls{}
}

// Reminder edits only change fields supported by the native schedule.update
// event. Recurrence is configured at creation and survives subsequent edits.
type browserReminderInput struct {
	Prompt   string    `json:"prompt"`
	DueAt    time.Time `json:"due_at"`
	Interval *string   `json:"interval,omitempty"`
}

func (s *Server) mutateBrowserReminder(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "http://"+r.Host {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "use this browser window to change reminders"})
		return
	}
	id, reminder := r.PathValue("id"), r.PathValue("reminder")
	if !validSessionID(id) || (r.Method != http.MethodPost && !validSessionID(reminder)) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session or reminder ID"})
		return
	}
	controls := s.scheduleControls()
	if (r.Method == http.MethodDelete && !controls.Remove) || (r.Method != http.MethodDelete && !controls.Create) {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "this schedule operation is disabled by the active profile"})
		return
	}
	var input browserReminderInput
	if r.Method != http.MethodDelete {
		if !decodeJSONLimit(w, r, &input, 32<<10) {
			return
		}
		input.Prompt = strings.TrimSpace(input.Prompt)
		if input.Prompt == "" || input.DueAt.IsZero() {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "enter a reminder and due time"})
			return
		}
		if input.Interval != nil {
			dur, err := time.ParseDuration(*input.Interval)
			if r.Method != http.MethodPost || err != nil || dur <= 0 {
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "set a positive repeat interval when creating the reminder"})
				return
			}
		}
	}
	// Use the same stripe as daemon deletion and avoid waiting behind a
	// generation that might itself be waiting on the browser.
	lock := s.sessionLock(id)
	if !lock.TryLock() {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "session is busy. Retry after this turn."})
		return
	}
	defer lock.Unlock()
	// The OS lock is also used by chat, CLI, and ACP. An active session
	// cannot lose an edit to a runtime that holds an older journal snapshot.
	writer, err := session.AcquireExistingLock(id)
	if err != nil {
		var busy *session.SessionLockedError
		if errors.As(err, &busy) {
			writeJSON(w, http.StatusConflict, ErrorResponse{Error: "session is open in another turn or frontend"})
		} else {
			writeSessionLoadError(w, id, err)
		}
		return
	}
	defer writer.Release()
	record, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}
	journal, err := eventlog.Rehydrate(record.Events, nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "unreadable session journal"})
		return
	}
	if len(record.Events) == 0 {
		engine.SeedJournalMessages(journal, session.ToRuntimeMessages(record.Messages))
	}
	manager := schedule.NewTurnManager(journal)
	if r.Method != http.MethodPost {
		item, ok := schedule.Fold(journal.Snapshot())[reminder]
		if !ok {
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "reminder not found in this session"})
			return
		}
		if stamp := r.Header.Get("If-Match"); stamp != "" && stamp != strconv.Quote(item.UpdatedAt.Format(time.RFC3339Nano)) {
			writeJSON(w, http.StatusPreconditionFailed, ErrorResponse{Error: "this reminder changed. Refresh session activity."})
			return
		}
	}
	if r.Method == http.MethodPost {
		interval := ""
		if input.Interval != nil {
			interval = *input.Interval
		}
		item, err := manager.Create(input.Prompt, input.DueAt, interval, input.Interval != nil)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not create reminder"})
			return
		}
		reminder = item.ID
	} else if r.Method == http.MethodPatch {
		journal.AppendScheduleUpdate(eventlog.ScheduleUpdateFact{ID: reminder, Prompt: &input.Prompt, DueAt: &input.DueAt})
	} else {
		if err := manager.Delete(reminder, "removed by user"); err != nil {
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not remove reminder"})
			return
		}
	}
	events := journal.Snapshot()
	added, err := eventlog.MarshalWire(events[len(record.Events):])
	if err != nil {
		writeSessionSaveError(w, err)
		return
	}
	record.Events = append(record.Events, added...)
	if err := session.Save(record); err != nil {
		writeSessionSaveError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	writeJSON(w, status, schedule.Fold(events)[reminder])
}
