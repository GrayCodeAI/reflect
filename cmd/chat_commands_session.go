package cmd

import (
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine"
	sessionfeature "github.com/GrayCodeAI/reflect/internal/features/session"
	workspacefeature "github.com/GrayCodeAI/reflect/internal/features/workspace"
	"github.com/GrayCodeAI/reflect/internal/hunkreview"
	"github.com/GrayCodeAI/reflect/internal/session"
)

func (m *chatModel) applyResumedSessionContext(saved *session.Session) string {
	if m == nil || saved == nil {
		return ""
	}
	m.sessionID = saved.ID
	if m.session == nil {
		return ""
	}
	m.session.SetPersistID(saved.ID)
	if saved.WorkMode != "" {
		_ = m.session.SetWorkMode(engine.WorkMode(saved.WorkMode))
	}
	if saved.CWD == "" {
		return ""
	}
	info, err := os.Stat(saved.CWD)
	if err != nil || !info.IsDir() {
		return ""
	}
	if m.session.WorkingDir() != saved.CWD {
		if m.session.HunkTracker() != nil {
			m.session.SetHunkTracker(hunkreview.NewTracker(saved.CWD, ""))
			m.hunkPicker = nil
		}
		m.session.SetWorkingDir(saved.CWD)
		// Rebuild workspace-scoped snapshots and memory on the next request.
		m.sessionBootstrapDone = false
	}
	if perm := m.session.PermSvc(); perm != nil {
		dirs := append([]string(nil), perm.AllowedDirs()...)
		if !slices.Contains(dirs, saved.CWD) {
			dirs = append(dirs, saved.CWD)
		}
		m.session.SetAllowedDirs(dirs)
	}
	m.statusLeftKey = saved.CWD
	m.statusLeftVal = shortenHomePath(saved.CWD)
	return saved.CWD
}

// continueSession leaves the current session for the saved one that load returns
// for id. If that is not possible, the chat stays where it is.
func (m *chatModel) continueSession(id string, load func(string) (*session.Session, error)) (saved *session.Session, dir string, err error) {
	lock := m.sessionLock
	if id != m.sessionID {
		if lock, err = session.AcquireExistingLock(id); err != nil {
			return nil, "", err
		}
		defer func() {
			if err != nil {
				lock.Release()
			}
		}()
	}
	if saved, err = load(id); err != nil {
		return nil, "", err
	}
	if err = saved.CheckWorkspace(nil); err != nil {
		return nil, "", err
	}
	if id != m.sessionID {
		m.saveSession()
	}
	hydrated := sessionfeature.Hydrate(saved)
	if err = m.session.RestoreConversation(hydrated.Runtime, saved.Events); err != nil {
		return nil, "", err
	}
	m.useSession(id, lock)
	dir = m.applyResumedSessionContext(saved)
	m.invalidateViewportCache()
	m.messages = []displayMsg{{role: "welcome", content: m.welcomeCache}}
	m.toolResultExpanded = nil
	for _, message := range hydrated.Display {
		m.messages = append(m.messages, displayFromHydrated(message))
	}
	if warning := saved.RecoveryWarning(); warning != "" {
		m.messages = append(m.messages, displayMsg{role: "system", content: warning})
	}
	return saved, dir, nil
}

// startSession gives the conversation, which the caller has emptied, a new ID.
func (m *chatModel) startSession() {
	id := genID()
	lock, err := session.AcquireLock(id)
	if err != nil {
		m.recordWALError(err)
	}
	m.useSession(id, lock)
}

// renameSession changes the ID of the current session.
func (m *chatModel) renameSession(id string) error {
	if id == m.sessionID {
		return nil
	}
	lock, err := session.AcquireLock(id)
	if err != nil {
		return err
	}
	m.saveSession()
	if err := sessionfeature.Rename(m.sessionID, id); err != nil {
		lock.Release()
		return err
	}
	m.useSession(id, lock)
	return nil
}

// useSession makes the chat save to session id, whose lock it gets, and gives
// up the session it had.
func (m *chatModel) useSession(id string, lock *session.LockFile) {
	if lock != m.sessionLock {
		m.sessionLock.Release()
	}
	if m.sessionID != id && m.session.HunkTracker() != nil {
		m.session.SetHunkTracker(hunkreview.NewTracker(m.session.WorkingDir(), ""))
		m.hunkPicker = nil
	}
	m.sessionID, m.sessionLock = id, lock
	m.session.SetPersistID(id)
	m.session.KeepWAL(id)
}

func formatResumedSessionBanner(saved *session.Session, resumedDir string) string {
	if saved == nil {
		return ""
	}
	note := fmt.Sprintf("Resumed session %s", saved.ID)
	if saved.ParentSessionID != "" {
		note = fmt.Sprintf("Resumed child session %s (parent: %s)", saved.ID, saved.ParentSessionID)
	}
	if saved.BranchSummary != "" {
		note += "\n" + saved.BranchSummary
	}
	if resumedDir != "" {
		note += "\nWorking directory: " + resumedDir
	}
	return note
}

type sessionSaveResultMsg struct{ err error }

func (m *chatModel) sessionSnapshot() sessionfeature.Snapshot {
	wal := m.session.Persistence().WAL()
	mark := wal.Mark()
	usage := m.session.CostValue().Snapshot()
	return sessionfeature.Snapshot{
		ID: m.sessionID, Model: m.session.Model(), Provider: m.session.Provider(),
		WorkMode: string(m.session.WorkMode()), SpentUSD: m.session.SpentUSD(),
		PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens,
		CacheReadTokens: usage.CacheReadTokens, CacheWriteTokens: usage.CacheWriteTokens,
		Messages: m.session.RawMessages(), Events: m.session.JournalWire(), Created: time.Now(), Arc: m.session.Arc(),
		Lock: m.sessionLock, WAL: wal, Mark: mark,
	}
}

// saveSession persists the current session to disk.
func (m *chatModel) saveSession() {
	snapshot := m.sessionSnapshot()
	if len(snapshot.Messages) == 0 {
		return
	}
	m.recordWALError(sessionfeature.Save(snapshot))
}

// saveSessionCmd returns a background tea.Cmd that persists the session. It
// captures the messages and metadata up front so the write happens off the UI
// thread (large sessions would otherwise hitch the completion frame).
// Atomic tmp+rename in session.Save makes backgrounding safe.
func (m *chatModel) saveSessionCmd() tea.Cmd {
	if m == nil || m.session == nil || m.sessionID == "" {
		return nil
	}
	snapshot := m.sessionSnapshot()
	if len(snapshot.Messages) == 0 {
		return nil
	}
	return func() tea.Msg {
		return sessionSaveResultMsg{err: sessionfeature.Save(snapshot)}
	}
}

func formatQuitResumeMessage(sessionID string) string {
	return sessionfeature.QuitResumeMessage(sessionID)
}

// pendingRewindRequest is a /rewind truncation awaiting the typed
// confirmation consumed in submitUserMessage (mirroring
// pendingYOLOConfirm): lastExchange rewinds one exchange via
// RemoveLastExchanges, otherwise checkpoint names the list ordinal
// to truncate through (re-derived against live RawMessages on
// confirm, so a stale target errors instead of truncating blindly).
type pendingRewindRequest struct {
	checkpoint   sessionfeature.Checkpoint
	lastExchange bool
}

const rewindUsage = "Usage: /rewind [checkpoint|last] — /rewind lists checkpoints; /rewind <n> rewinds to checkpoint n; /rewind last undoes the last exchange"

// handleRewindCommand implements /rewind (improve4 batch B):
//
//   - /rewind        lists checkpoints derived from RawMessages
//   - /rewind <n>    rewinds to checkpoint n (persist-first, then a
//     typed y/yes confirmation before anything is truncated)
//   - /rewind last   undoes the last exchange (the pre-batch-B /rewind)
//     with the same confirmation
func (m *chatModel) handleRewindCommand(parts []string) (tea.Model, tea.Cmd) {
	if m.session == nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No active session."})
		return m, nil
	}
	if len(parts) > 2 {
		m.messages = append(m.messages, displayMsg{role: "error", content: rewindUsage})
		return m, nil
	}
	raw := m.session.RawMessages()
	if len(parts) <= 1 {
		checkpoints := sessionfeature.ListCheckpoints(raw)
		var b strings.Builder
		b.WriteString("Rewind checkpoints:\n")
		b.WriteString(sessionfeature.FormatCheckpointList(checkpoints))
		if len(checkpoints) > 0 {
			b.WriteString("Usage: /rewind <n> rewinds to checkpoint n; /rewind last undoes the last exchange.\n")
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimRight(b.String(), "\n")})
		return m, nil
	}
	if m.waiting {
		m.messages = append(m.messages, displayMsg{role: "system", content: "Wait for the current response to finish, then run /rewind."})
		m.viewDirty = true
		m.updateViewportContent()
		return m, nil
	}
	arg := strings.TrimSpace(parts[1])
	if strings.EqualFold(arg, "last") {
		if _, removed := sessionfeature.RemoveLastExchanges(raw, 1); removed == 0 {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Nothing to rewind."})
			return m, nil
		}
		// Persist the pre-rewind transcript first (the /clone
		// saveSession pattern) so a crash before the next save
		// recovers the full conversation, then confirm.
		m.saveSession()
		m.pendingRewind = &pendingRewindRequest{lastExchange: true}
		m.messages = append(m.messages, displayMsg{role: "system", content: "Undo the last exchange? This removes the most recent user/assistant exchange from context. Type y to confirm, anything else cancels."})
		return m, nil
	}
	checkpoints := sessionfeature.ListCheckpoints(raw)
	cp, err := sessionfeature.ParseCheckpointArg(arg, checkpoints)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error() + "\n" + rewindUsage})
		return m, nil
	}
	removed := len(raw) - (cp.Index + 1)
	if removed <= 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Already at checkpoint [%d] — nothing to rewind.", cp.Ordinal)})
		return m, nil
	}
	m.saveSession()
	m.pendingRewind = &pendingRewindRequest{checkpoint: cp}
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Rewind to checkpoint [%d] %s (msg %d): %s\nThis removes %d message(s) after it. Type y to confirm, anything else cancels.", cp.Ordinal, cp.Role, cp.Index, cp.Preview, removed)})
	return m, nil
}

// executePendingRewind applies a confirmed rewind: truncate the raw
// conversation through the established LoadMessages path, trim the
// matching display entries, and report what was removed.
func (m *chatModel) executePendingRewind(pending *pendingRewindRequest) {
	if m.session == nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No active session."})
		return
	}
	raw := m.session.RawMessages()
	if pending.lastExchange {
		msgs, removed := sessionfeature.RemoveLastExchanges(raw, 1)
		if removed == 0 {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Nothing to rewind."})
			return
		}
		m.session.LoadMessages(msgs)
		m.trimDisplayForRewind(sessionfeature.DisplayCountForMessages(raw[len(msgs):]))
		m.invalidateViewportCache()
		m.viewDirty = true
		m.messages = append(m.messages, displayMsg{role: "system", content: "Rewound last exchange."})
		return
	}
	checkpoints := sessionfeature.ListCheckpoints(raw)
	if pending.checkpoint.Ordinal < 0 || pending.checkpoint.Ordinal >= len(checkpoints) {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Rewind failed: checkpoint [%d] is no longer available.", pending.checkpoint.Ordinal)})
		return
	}
	cp := checkpoints[pending.checkpoint.Ordinal]
	truncated, removed, err := sessionfeature.TruncateToCheckpoint(raw, cp)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Rewind failed: " + err.Error()})
		return
	}
	if removed == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Already at checkpoint [%d] — nothing to rewind.", cp.Ordinal)})
		return
	}
	m.session.LoadMessages(truncated)
	m.trimDisplayForRewind(sessionfeature.DisplayCountForMessages(raw[len(truncated):]))
	m.invalidateViewportCache()
	m.viewDirty = true
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Rewound to checkpoint [%d] %s (msg %d). Removed %d message(s).", cp.Ordinal, cp.Role, cp.Index, removed)})
}

// trimDisplayForRewind drops displayCount displayable entries from
// the tail of the display transcript (transient system/error notices
// are dropped without counting, and the welcome entry at index 0 is
// never removed) — the /drop heuristic, generalized from pairs to
// the removed raw tail's display count.
func (m *chatModel) trimDisplayForRewind(displayCount int) {
	removed := 0
	for removed < displayCount && len(m.messages) > 1 {
		idx := len(m.messages) - 1
		role := m.messages[idx].role
		m.messages = m.messages[:idx]
		if role != "system" && role != "error" {
			removed++
		}
	}
}

// handleSessionCommand dispatches session-management slash commands.
func (m *chatModel) handleSessionCommand(cmd string, parts []string, text string) (tea.Model, tea.Cmd) {
	switch cmd {
	case "/quit", "/exit":
		// Re-enable system sleep before the canonical quit sequence.
		sessionfeature.StopBackgroundWork(sessionfeature.CleanupHooks{SleepCancel: m.sleepCancel})
		m.sleepCancel = nil
		return m.quitModel()

	case "/clear":
		if m.manualCompacting {
			return m.cancelManualCompact("Compaction cancelled.")
		}
		sessionfeature.StopBackgroundWork(sessionfeature.CleanupHooks{LoopCancel: m.loopCancel, ParallelCancel: m.parallelCancel})
		m.forgetBackgroundRuns()
		m.messages = []displayMsg{{role: "system", content: "Conversation cleared."}}
		m.toolResultExpanded = nil
		m.invalidateViewportCache()
		m.viewDirty = true
		m.autoScroll = false
		return m, nil

	case "/compact":
		if m.manualCompacting {
			return m.cancelManualCompact("Compaction cancelled.")
		}
		if m.waiting {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Wait for the current response to finish, then run /compact."})
			m.viewDirty = true
			m.updateViewportContent()
			return m, nil
		}
		return m.startManualCompact()

	case "/diff":
		// P1-4 bases: /diff [head|staged|checkpoint|<rev>]. Default keeps the
		// historical working-tree behavior.
		base := ""
		if len(parts) >= 2 {
			base = parts[1]
		}
		if strings.EqualFold(base, "checkpoint") || strings.EqualFold(base, "agent") {
			m.messages = append(m.messages, displayMsg{role: "system", content: m.agentCheckpointDiffReport()})
			return m, nil
		}
		output, err := workspacefeature.DiffForBase(base)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error() + "\nUsage: /diff [head|staged|checkpoint|<rev>]"})
			return m, nil
		}
		if output == "" {
			m.messages = append(m.messages, displayMsg{role: "system", content: "No changes detected."})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: output})
		return m, nil

	case "/history":
		report, found, err := sessionfeature.HistoryReport()
		if err != nil || !found {
			m.messages = append(m.messages, displayMsg{role: "system", content: "No saved sessions."})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: report})
		return m, nil

	case "/recover":
		if len(parts) >= 2 {
			// Resume specific session
			var note string
			s, resumedDir, err := m.continueSession(parts[1], func(id string) (s *session.Session, err error) {
				s, note, err = sessionfeature.Resume(id)
				return s, err
			})
			if err != nil {
				m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
				return m, nil
			}
			msgText := fmt.Sprintf("Recovered: %s\nSession %s ready (%d msgs)", note, s.ID, len(s.Messages))
			if resumedDir != "" && s.ParentSessionID != "" {
				msgText += "\nWorking directory: " + resumedDir
			}
			m.messages = append(m.messages, displayMsg{role: "system", content: msgText})
			m.viewDirty = true
			m.autoScroll = false
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: sessionfeature.RecoveryReport(sessionfeature.RecoveryCandidates())})
		return m, nil

	case "/resume":
		if len(parts) < 2 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /resume <session-id>"})
			return m, nil
		}
		saved, resumedDir, err := m.continueSession(parts[1], sessionfeature.Load)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: formatResumedSessionBanner(saved, resumedDir)})
		m.viewDirty = true
		m.autoScroll = false
		return m, nil

	case "/fork":
		// If convodag is active, fork from the current head node
		if m.session.Persistence().Graph() != nil && !session.UsesGenerationStorage() {
			headID := m.session.ConvoHead()
			if headID == "" {
				m.messages = append(m.messages, displayMsg{role: "error", content: "No conversation to fork from."})
				return m, nil
			}
			forkID, err := m.session.ForkConversation(headID)
			if err != nil {
				m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
				return m, nil
			}
			shortHead := headID
			if len(shortHead) > 8 {
				shortHead = shortHead[:8]
			}
			shortFork := forkID
			if len(shortFork) > 8 {
				shortFork = shortFork[:8]
			}
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Forked at %s → new branch %s\nYou can now take a different approach. Use /branches to see all branches.", shortHead, shortFork)})
			return m, nil
		}
		// Generation storage gives the branch an independent durable session.
		atIndex := len(m.session.RawMessages()) - 1
		atIndex = sessionfeature.ParseForkIndex(parts[1:], atIndex)
		if atIndex < 0 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "No messages to fork from."})
			return m, nil
		}
		if session.UsesGenerationStorage() {
			if err := sessionfeature.Save(m.sessionSnapshot()); err != nil {
				m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
				return m, nil
			}
		}
		forked, err := sessionfeature.ForkAtMessage(m.sessionID, atIndex)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Forked session %s from %s at index %d", forked.ID, m.sessionID, atIndex)})
		return m, nil

	case "/tree":
		// Render the conversation DAG (G10). RenderTree marks the active
		// leaf with " *"; ActiveLeaf names it explicitly below the tree.
		if m.session == nil || m.session.Persistence() == nil || m.session.Persistence().Graph() == nil {
			m.messages = append(m.messages, displayMsg{role: "system", content: "No conversation tree (DAG not active)."})
			return m, nil
		}
		graph := m.session.Persistence().Graph()
		rendered, err := graph.RenderTree()
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		content := rendered
		if leaf, leafErr := graph.ActiveLeaf(); leafErr == nil && leaf != nil {
			if summary, sumErr := graph.BranchSummary(leaf.ID); sumErr == nil && summary != "" {
				content += fmt.Sprintf("\nActive leaf: %s", summary)
			}
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: content})
		return m, nil

	case "/clone":
		// Clone the whole current session under a new ID (G10). The clone
		// records ParentSessionID/BranchSummary lineage and the current
		// session is left untouched (use /resume <id> to switch to it).
		if len(parts) > 2 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /clone [new-session-id]"})
			return m, nil
		}
		if m.sessionID == "" {
			m.messages = append(m.messages, displayMsg{role: "error", content: "No current session to clone."})
			return m, nil
		}
		newID := ""
		if len(parts) == 2 {
			newID = parts[1]
		}
		// CloneSession loads the source from disk; persist the live
		// session first (mirroring the /fork generation path) so unsaved
		// turns are included. saveSession is a no-op for empty sessions,
		// in which case CloneSession surfaces the load error below.
		m.saveSession()
		clone, err := session.CloneSession(m.sessionID, newID)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Cloned session %s → %s\nParent: %s\nUse /resume %s to switch to the clone.", m.sessionID, clone.ID, clone.ParentSessionID, clone.ID)})
		return m, nil

	case "/export":
		format := "md"
		if len(parts) >= 2 {
			parsedFormat, ok := sessionfeature.ParseExportFormat(parts[1])
			if !ok {
				m.messages = append(m.messages, displayMsg{
					role: "system",
					content: "Usage: /export [format]\n" +
						"  /export        — export as Markdown (default)\n" +
						"  /export md     — export as Markdown\n" +
						"  /export json   — export as structured JSON\n" +
						"  /export txt    — export as plain text",
				})
				return m, nil
			}
			format = parsedFormat
		}
		exportPath, err := exportSession(m, format)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		} else {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Exported to: %s", exportPath)})
		}
		return m, nil

	case "/share":
		exportPath, err := writeRedactedChatMarkdownExport(m)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		} else {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Session saved to: %s\nShare this file or paste its contents.", exportPath)})
		}
		return m, nil

	case "/rename":
		if len(parts) < 2 {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Usage: /rename <new-session-name>"})
			return m, nil
		}
		newName := parts[1]
		if err := session.ValidateID(newName); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Invalid session name: %v", err)})
			return m, nil
		}
		if err := m.renameSession(newName); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		} else {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Session renamed to: %s", newName)})
		}
		return m, nil

	case "/tag":
		if len(parts) < 2 {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Usage: /tag <label>"})
			return m, nil
		}
		if err := sessionfeature.AddTag(m.sessionID, parts[1]); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		} else {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Tagged: %s", parts[1])})
		}
		return m, nil

	case "/search":
		if len(parts) < 2 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /search <query>"})
			return m, nil
		}
		query := sessionfeature.SearchQuery(text)
		report, found, err := sessionfeature.SearchReport(query, 10)
		if err != nil || !found {
			m.messages = append(m.messages, displayMsg{role: "system", content: "No results found."})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: report})
		return m, nil

	case "/clean":
		days := sessionfeature.ParsePositiveDays(parts[1:], 30)
		removed, err := sessionfeature.CleanOld(time.Duration(days) * 24 * time.Hour)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Cleaned %d sessions older than %d days.", removed, days)})
		return m, nil

	case "/compress":
		days := sessionfeature.ParsePositiveDays(parts[1:], 7)
		count, err := sessionfeature.CompressOld(time.Duration(days) * 24 * time.Hour)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Compressed %d sessions older than %d days.", count, days)})
		return m, nil

	case "/rewind":
		return m.handleRewindCommand(parts)

	case "/drop":
		if m.waiting {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Wait for the current response to finish, then run /drop."})
			m.viewDirty = true
			m.updateViewportContent()
			return m, nil
		}
		sessionfeature.StopBackgroundWork(sessionfeature.CleanupHooks{
			LoopCancel: m.loopCancel, ParallelCancel: m.parallelCancel, SleepCancel: m.sleepCancel,
		})
		m.forgetBackgroundRuns()
		m.sleepCancel = nil
		// Drop the last N exchanges (user+assistant pairs) from context.
		n, err := sessionfeature.ParsePositiveCount(parts[1:], 1)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /drop [N] (N must be a positive integer)"})
			return m, nil
		}
		if m.session.MessageCount() <= 2 {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Nothing to drop."})
			return m, nil
		}
		raw := m.session.RawMessages()
		msgs, dropped := sessionfeature.RemoveLastExchanges(raw, n)
		if dropped > 0 {
			m.session.LoadMessages(msgs)
			m.trimDisplayForRewind(sessionfeature.DisplayCountForMessages(raw[len(msgs):]))
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Dropped %d exchange(s).", dropped)})
		m.invalidateViewportCache()
		m.viewDirty = true
		return m, nil

	case "/retry":
		if last, ok := m.history.Last(); ok {
			if m.queueBehindStoppedTurn(last, last) {
				return m, nil
			}
			if raw := m.session.RawMessages(); len(raw) > 2 {
				if msgs, removed := sessionfeature.RemoveLastExchanges(raw, 1); removed > 0 {
					m.session.LoadMessages(msgs)
					m.trimDisplayForRewind(sessionfeature.DisplayCountForMessages(raw[len(msgs):]))
				}
			}
			m.messages = append(m.messages, displayMsg{role: "user", content: last})
			m.session.AddUser(last)
			m.waiting = true
			m.autoScroll = true
			m.spinnerVerb = spinnerVerbs[rand.Intn(len(spinnerVerbs))] // #nosec G404 -- non-cryptographic use (random spinner verb selection)
			m.brailleSpinner.SetLabel(m.spinnerVerb)
			m.startStream()
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "error", content: "No previous message to retry."})
		return m, nil

	case "/new":
		m.saveSession()
		sessionfeature.StopBackgroundWork(sessionfeature.CleanupHooks{
			LoopCancel: m.loopCancel, ParallelCancel: m.parallelCancel,
			SleepCancel: m.sleepCancel, WatcherStop: m.watcherStop,
		})
		m.forgetBackgroundRuns()
		m.sleepCancel = nil
		m.watcherStop = nil
		m.invalidateViewportCache()
		m.messages = []displayMsg{{role: "welcome", content: m.welcomeCache}}
		if err := m.session.RestoreConversation(nil, nil); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.startSession()
		m.termCtx.Reset()
		m.ghostText.Clear()
		m.messages = append(m.messages, displayMsg{role: "system", content: "New session started."})
		return m, nil

	case "/session":
		info := fmt.Sprintf("Session: %s\nModel: %s/%s\nSpec stage: %s\nMessages: %d\nTools: %d\n%s",
			m.sessionID, m.session.Provider(), m.session.Model(),
			specStageLabel(m.session), m.session.MessageCount(), len(m.registry.RelayTools()), m.session.CostValue().Summary())
		m.messages = append(m.messages, displayMsg{role: "system", content: info})
		return m, nil

	case "/snapshot":
		return m.handleSnapshot(text)

	case "/integrity":
		report, err := sessionfeature.IntegrityReport(m.sessionID)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Could not load current session: " + err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: report})
		return m, nil
	}

	return m, nil
}
