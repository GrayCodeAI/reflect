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
// Esc/q closes. It complements the activity-grouping transcript UI: edit
// groups hint at /hunks, and this picker acts on the same per-turn hunks.
type HunkPicker struct {
	open    bool
	hunks   []hunkreview.Hunk
	sel     int
	tracker *hunkreview.Tracker
	status  string // last action result (e.g. reject conflict), shown in view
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
	p.open = true
	return nil
}

// Close hides the picker.
func (p *HunkPicker) Close() { p.open = false }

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

// Update handles keys. handled=true means the picker consumed the event.
func (p *HunkPicker) Update(msg tea.KeyMsg) (handled bool) {
	if !p.open {
		return false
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
		}
		return true
	}
}

// View renders the picker overlay content.
func (p *HunkPicker) View() string {
	var b strings.Builder
	b.WriteString(" Agent hunks — review (P1-4)\n")
	b.WriteString("  ↑/↓ or j/k move · a accept · r reject · A accept all · Enter/Esc/q close\n")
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
