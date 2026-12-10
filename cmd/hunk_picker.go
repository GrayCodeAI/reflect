package cmd

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/hunkreview"
)

// HunkPicker is the P1-4 keyboard-driven review UI over the agent patch
// set: ↑/↓ (or j/k) move, `a` accepts the selected hunk, `r` rejects it
// (reverse-applies only that hunk — the user's own edits in the same file
// are preserved by the baseline-relative patch model), `A` accepts all,
// `R` rejects all (two-step inline confirm, then the tracker's
// RestoreBaseline puts every agent-touched file back to its turn baseline —
// user pre-edits captured in the baseline are preserved), Esc/q closes. It
// complements the activity-grouping transcript UI: edit groups hint at
// /hunks, and this picker acts on the same per-turn hunks.
type HunkPicker struct {
	open    bool
	hunks   []hunkreview.Hunk
	sel     int
	tracker *hunkreview.Tracker
	status  string // last action result (e.g. reject conflict), shown in view
	// confirmingRejectAll arms the destructive reject-all: the next
	// R/Enter/y key executes RestoreBaseline, Esc/n/q cancels. Any other
	// key is swallowed while armed so navigation cannot slip past it.
	confirmingRejectAll bool
}

func NewHunkPicker(tracker *hunkreview.Tracker) *HunkPicker {
	return &HunkPicker{tracker: tracker}
}

// IsOpen reports whether the picker overlay is visible.
func (p *HunkPicker) IsOpen() bool { return p.open }

// Open loads the tracker's current agent hunks and shows the picker.
func (p *HunkPicker) Open() error {
	if p.tracker == nil {
		return fmt.Errorf("hunk tracking is not enabled for this session")
	}
	hunks, err := p.tracker.Hunks(context.Background())
	if err != nil {
		return err
	}
	p.hunks = hunks
	p.sel = 0
	p.status = ""
	p.confirmingRejectAll = false
	p.open = true
	return nil
}

// Close hides the picker.
func (p *HunkPicker) Close() {
	p.open = false
	p.confirmingRejectAll = false
}

// Refresh reloads hunks after a reject/accept (rejected hunks disappear
// from the patch set because the working tree changed).
func (p *HunkPicker) Refresh() {
	if p.tracker == nil {
		return
	}
	hunks, err := p.tracker.Hunks(context.Background())
	if err != nil {
		p.status = err.Error()
		return
	}
	p.hunks = hunks
	if p.sel >= len(p.hunks) {
		p.sel = max(0, len(p.hunks)-1)
	}
}

func (p *HunkPicker) selected() *hunkreview.Hunk {
	if p.sel < 0 || p.sel >= len(p.hunks) {
		return nil
	}
	return &p.hunks[p.sel]
}

// cancelRejectAll disarms the reject-all confirm without touching files.
func (p *HunkPicker) cancelRejectAll() {
	p.confirmingRejectAll = false
	p.status = "reject-all cancelled"
}

// rejectAll executes the confirmed reject-all: RestoreBaseline returns
// every agent-touched file to its turn baseline (deleting agent-created
// files, preserving user edits already present in the baseline). A partial
// failure (e.g. a file whose baseline was skipped at capture) is surfaced
// verbatim in the status line; the picker then refreshes from the tree.
func (p *HunkPicker) rejectAll() {
	p.confirmingRejectAll = false
	if p.tracker == nil {
		p.status = "hunk tracking is not enabled for this session"
		return
	}
	if err := p.tracker.RestoreBaseline(context.Background()); err != nil {
		p.status = err.Error()
	} else {
		p.status = "rejected all hunks — turn baseline restored (user edits preserved)"
	}
	p.Refresh()
}

// updateConfirmRejectAll handles keys while the reject-all confirm is
// armed. R/Enter/y executes, Esc/n/q cancels; everything else is consumed
// and ignored so the destructive action cannot be triggered accidentally
// by navigation or accept/reject keys.
func (p *HunkPicker) updateConfirmRejectAll(msg tea.KeyMsg) bool {
	switch msg.Key().Code {
	case tea.KeyEsc:
		p.cancelRejectAll()
		return true
	case tea.KeyEnter:
		p.rejectAll()
		return true
	}
	switch msg.String() {
	case "R", "y", "Y":
		p.rejectAll()
	case "q", "n", "N":
		p.cancelRejectAll()
	}
	return true
}

// Update handles keys. handled=true means the picker consumed the event.
func (p *HunkPicker) Update(msg tea.KeyMsg) (handled bool) {
	if !p.open {
		return false
	}
	if p.confirmingRejectAll {
		return p.updateConfirmRejectAll(msg)
	}
	switch msg.Key().Code {
	case tea.KeyEsc:
		p.Close()
		return true
	case tea.KeyUp:
		if p.sel > 0 {
			p.sel--
		}
		return true
	case tea.KeyDown:
		if p.sel < len(p.hunks)-1 {
			p.sel++
		}
		return true
	case tea.KeyEnter:
		p.Close()
		return true
	default:
		switch msg.String() {
		case "q":
			p.Close()
		case "j":
			if p.sel < len(p.hunks)-1 {
				p.sel++
			}
		case "k":
			if p.sel > 0 {
				p.sel--
			}
		case "a":
			if h := p.selected(); h != nil {
				p.tracker.AcceptHunk(h.ID)
				p.status = fmt.Sprintf("accepted %s %s", h.File, h.Header)
				p.Refresh()
			}
		case "A":
			for _, h := range p.hunks {
				p.tracker.AcceptHunk(h.ID)
			}
			p.status = "accepted all hunks"
			p.Refresh()
		case "r":
			if h := p.selected(); h != nil {
				if err := p.tracker.RejectHunk(context.Background(), h.ID); err != nil {
					p.status = err.Error()
				} else {
					p.status = fmt.Sprintf("rejected %s %s (user edits preserved)", h.File, h.Header)
					p.Refresh()
				}
			}
		case "R":
			if len(p.hunks) == 0 {
				p.status = "no agent hunks to reject"
			} else {
				p.confirmingRejectAll = true
				p.status = fmt.Sprintf("reject all %d hunks and restore the turn baseline? R/Enter/y confirms, Esc/n/q cancels", len(p.hunks))
			}
		}
		return true
	}
}

// View renders the picker overlay content.
func (p *HunkPicker) View() string {
	var b strings.Builder
	b.WriteString(" Agent hunks — review (P1-4)\n")
	b.WriteString("  ↑/↓ or j/k move · a accept · r reject · A accept all · R reject all · Enter/Esc/q close\n")
	b.WriteString("  " + hunkreview.BlindSpotNotice + "\n\n")
	if len(p.hunks) == 0 {
		b.WriteString("  No agent hunks this turn.\n")
	}
	for i, h := range p.hunks {
		marker := "  "
		if i == p.sel {
			marker = "▶ "
		}
		decision := "pending"
		if h.Decision != "" {
			decision = h.Decision
		}
		b.WriteString(fmt.Sprintf("%s%s %s (+%d -%d) [%s]\n", marker, h.File, h.Header, h.Added, h.Removed, decision))
	}
	if h := p.selected(); h != nil {
		b.WriteString("\n")
		lines := strings.Split(strings.TrimSuffix(h.Patch, "\n"), "\n")
		preview := lines
		if len(preview) > 14 {
			preview = preview[:14]
		}
		for _, l := range preview {
			b.WriteString("    " + l + "\n")
		}
		if len(lines) > 14 {
			b.WriteString(fmt.Sprintf("    … (+%d more lines)\n", len(lines)-14))
		}
	}
	if p.status != "" {
		b.WriteString("\n  " + p.status + "\n")
	}
	return b.String()
}

// agentCheckpointDiffReport renders `/diff checkpoint`: the full agent
// patch set (baseline→current) for this turn.
func (m *chatModel) agentCheckpointDiffReport() string {
	if m.session == nil || m.session.HunkTracker() == nil {
		return "Hunk tracking is not enabled for this session.\n" + hunkreview.BlindSpotNotice
	}
	tr := m.session.HunkTracker()
	hunks, err := tr.Hunks(context.Background())
	if err != nil {
		return "Could not compute agent checkpoint diff: " + err.Error()
	}
	if len(hunks) == 0 {
		return "No agent changes recorded this turn.\n" + hunkreview.BlindSpotNotice
	}
	var b strings.Builder
	for _, h := range hunks {
		b.WriteString(h.Patch)
		if !strings.HasSuffix(h.Patch, "\n") {
			b.WriteString("\n")
		}
	}
	out := b.String()
	if len(out) > 10000 {
		out = out[:10000] + "\n(diff too large, truncated — use /hunks to review per hunk)"
	}
	return out
}
