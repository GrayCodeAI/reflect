package cmd

import (
	"context"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
	"github.com/mattn/go-runewidth"

	sessionfeature "github.com/GrayCodeAI/reflect/internal/features/session"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/sessionquery"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

// sessionPickerFTSSearch returns the IDs of sessions whose indexed message
// bodies match query, in FTS rank order. It reads the existing FTS5 index
// (svc.DB().Search) WITHOUT syncing: the picker runs on the TUI keypress
// path and must not block on an index sync per keystroke — CLI search and
// the SessionQuery tool sync the index. Availability is therefore
// best-effort: any failure yields no IDs and the picker keeps its exact
// historical substring behaviour. A var so tests can stub the index.
var sessionPickerFTSSearch = func(ctx context.Context, query string) ([]string, error) {
	svc, err := sessionquery.DefaultService()
	if err != nil {
		return nil, err
	}
	res, err := svc.DB().Search(ctx, sessionquery.SearchParams{Query: query, Limit: 50})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(res.Matches))
	seen := make(map[string]bool, len(res.Matches))
	for _, match := range res.Matches {
		if !seen[match.SessionID] {
			seen[match.SessionID] = true
			ids = append(ids, match.SessionID)
		}
	}
	return ids, nil
}

// applySessionPickerFilter filters the session entries based on the current search query.
// Matches against session ID, preview text, and CWD. Results are scored by relevance
// and recency. Sessions matched only by FTS5 body search (message content
// beyond the preview) are appended after the substring-ranked results, in
// FTS rank order; when FTS is unavailable the result is exactly the
// historical substring filter.
func (m *chatModel) applySessionPickerFilter() {
	filtered := sessionfeature.FilterEntries(m.sessionPickerEntries, m.sessionPickerInput)
	if ids := m.sessionPickerFTSIDs(m.sessionPickerInput); len(ids) > 0 {
		present := make(map[string]bool, len(filtered))
		for _, e := range filtered {
			present[e.ID] = true
		}
		byID := make(map[string]session.Entry, len(m.sessionPickerEntries))
		for _, e := range m.sessionPickerEntries {
			if _, ok := byID[e.ID]; !ok {
				byID[e.ID] = e
			}
		}
		for _, id := range ids {
			if present[id] {
				continue
			}
			if e, ok := byID[id]; ok {
				filtered = append(filtered, e)
				present[id] = true
			}
		}
	}
	m.sessionPickerFiltered = filtered
	m.sessionPickerSel = 0
}

// sessionPickerFTSIDs returns FTS body-match session IDs for query, memoized
// per exact input string. Empty queries and "space:" group queries keep the
// pure substring semantics (FilterEntries owns them) and never consult FTS.
func (m *chatModel) sessionPickerFTSIDs(query string) []string {
	if strings.TrimSpace(query) == "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "space:") {
		return nil
	}
	if m.sessionPickerFTSCacheQuery == query {
		return m.sessionPickerFTSCacheIDs
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	ids, err := sessionPickerFTSSearch(ctx, query)
	cancel()
	if err != nil {
		ids = nil
	}
	m.sessionPickerFTSCacheQuery = query
	m.sessionPickerFTSCacheIDs = ids
	return ids
}

// renderSessionPickerOverlay renders the Ctrl+S session picker overlay.
func (m *chatModel) renderSessionPickerOverlay(viewWidth int) string {
	if !m.sessionPickerOpen {
		return ""
	}

	maxVisible := 8
	if viewWidth < 60 {
		viewWidth = 60
	}
	boxWidth := viewWidth - 4
	if boxWidth > 80 {
		boxWidth = 80
	}

	var b strings.Builder

	// Title
	b.WriteString(overlayTitleStyle().Render("  Session Picker"))
	b.WriteString(overlayDimStyle().Render("  (Esc to cancel, Enter to resume)"))
	b.WriteString("\n\n")

	// Search input display
	queryDisplay := m.sessionPickerInput
	if queryDisplay == "" {
		queryDisplay = "type to filter sessions..."
	}
	b.WriteString("  ")
	b.WriteString(overlaySearchIconStyle().Render(icons.Magnify() + " "))
	if m.sessionPickerInput == "" {
		b.WriteString(overlayDimStyle().Italic(true).Render(queryDisplay))
	} else {
		b.WriteString(overlaySearchValueStyle().Render(queryDisplay))
	}
	b.WriteString("\n\n")

	// Results
	if len(m.sessionPickerFiltered) == 0 {
		if len(m.sessionPickerEntries) == 0 {
			b.WriteString(overlayDimStyle().Italic(true).Render("  No saved sessions found"))
		} else {
			b.WriteString(overlayDimStyle().Italic(true).Render("  No matching sessions"))
		}
	} else {
		start := 0
		if m.sessionPickerSel >= maxVisible {
			start = m.sessionPickerSel - maxVisible + 1
		}
		end := start + maxVisible
		if end > len(m.sessionPickerFiltered) {
			end = len(m.sessionPickerFiltered)
		}

		for i := start; i < end; i++ {
			entry := m.sessionPickerFiltered[i]
			line := formatSessionEntry(entry, m.sessionPickerInput, boxWidth-4)
			if i == m.sessionPickerSel {
				// Selected item: add a marker and use distinct style (consistent with history search).
				marker := overlaySelectionMarkerStyle().Render("> ")
				b.WriteString(overlaySelectedStyle().Width(boxWidth).Render(marker + line))
			} else {
				b.WriteString(overlayItemStyle().Width(boxWidth).Render("  " + line))
			}
			b.WriteString("\n")
		}

		// Scroll indicator
		if len(m.sessionPickerFiltered) > maxVisible {
			b.WriteString(overlayDimStyle().Render("  " + strconv.Itoa(m.sessionPickerSel+1) + "/" + strconv.Itoa(len(m.sessionPickerFiltered)) + " sessions"))
		}

		// Share detail for the selected session (Gap-02 P1): deeplink + export
		// path, cached per selection to avoid reloading on every frame.
		if sel := m.sessionPickerFiltered[m.sessionPickerSel]; sel.ID != "" {
			b.WriteString("\n")
			b.WriteString(m.sessionPickerDetailFor(sel))
		}
	}

	return overlayBoxStyle().Width(boxWidth).Render(b.String())
}

// sessionPickerDetailFor returns the cached share detail (deeplink + export
// path + model) for a selected session entry. The deeplink is computed once per
// selection and cached on the model.
func (m *chatModel) sessionPickerDetailFor(e session.Entry) string {
	if m.sessionPickerDetailID == e.ID && m.sessionPickerDetailCached != "" {
		return m.sessionPickerDetailCached
	}
	var b strings.Builder
	if e.Model != "" {
		b.WriteString(overlayDimStyle().Render("  model: "+e.Model) + "\n")
	}
	b.WriteString(overlayDimStyle().Render("  export: "+e.ExportPath) + "\n")
	if link := session.ShareLinkForID(e.ID); link != "" {
		b.WriteString(overlayDimStyle().Render("  share:  " + link))
	}
	detail := strings.TrimRight(b.String(), "\n")
	m.sessionPickerDetailID = e.ID
	m.sessionPickerDetailCached = detail
	return detail
}

// formatSessionEntry formats a single session entry for display.
// Shows: ID, preview, CWD (shortened), and time-ago.
func formatSessionEntry(e session.Entry, query string, maxWidth int) string {
	// Ensure minimum width to avoid negative calculations.
	if maxWidth < 20 {
		maxWidth = 20
	}

	// Format: "  ID  preview  [cwd]  time-ago"
	idStr := e.ID
	if len(idStr) > 8 {
		idStr = idStr[:8]
	}

	preview := e.Label()
	if preview == "" {
		preview = "(no messages)"
	}

	// Shorten CWD for display.
	cwdStr := ""
	if e.CWD != "" {
		cwdStr = shortenHomePath(e.CWD)
		if len(cwdStr) > 20 {
			cwdStr = "..." + toolsafety.TruncateTailToUTF8Boundary(cwdStr, 17)
		}
		cwdStr = "[" + cwdStr + "]"
	}

	// Time ago.
	timeAgo := formatTimeAgo(e.UpdatedAt)

	// Build the line: ID + preview + cwd + time-ago. Sessions in a Space
	// group (G43) show "[space]" after the ID; ungrouped sessions render
	// exactly as before.
	leftPart := "  " + idStr + "  "
	if e.Space != "" {
		leftPart += "[" + e.Space + "] "
	}
	rightPart := "  " + cwdStr + "  " + timeAgo + " "

	// Calculate available width for preview.
	leftW := runewidth.StringWidth(leftPart)
	rightW := runewidth.StringWidth(rightPart)
	previewMaxW := maxWidth - leftW - rightW
	if previewMaxW < 10 {
		previewMaxW = 10
	}

	previewDisplay := preview
	if runewidth.StringWidth(previewDisplay) > previewMaxW {
		previewDisplay = truncateString(previewDisplay, previewMaxW)
	}

	// Highlight match in preview. indexFold returns a byte span in the original
	// string, so the slice never splits a multi-byte rune even when case-folding
	// changes a rune's encoded length.
	if query != "" {
		if idx, matchLen := indexFold(previewDisplay, query); idx >= 0 {
			matched := previewDisplay[idx : idx+matchLen]
			previewDisplay = previewDisplay[:idx] + overlayMatchStyle().Render(matched) + previewDisplay[idx+matchLen:]
		}
	}

	// Pad preview to fill the gap.
	previewW := runewidth.StringWidth(preview)
	if previewW < previewMaxW {
		previewDisplay += strings.Repeat(" ", previewMaxW-previewW)
	}

	return leftPart + previewDisplay + rightPart
}

// formatTimeAgo returns a human-readable relative time string.
func formatTimeAgo(t time.Time) string {
	d := time.Since(t)
	if d < time.Minute {
		return "now"
	}
	if d < time.Hour {
		m := int(d.Minutes())
		if m == 1 {
			return "1m ago"
		}
		return strconv.Itoa(m) + "m ago"
	}
	if d < 24*time.Hour {
		h := int(d.Hours())
		if h == 1 {
			return "1h ago"
		}
		return strconv.Itoa(h) + "h ago"
	}
	if d < 30*24*time.Hour {
		days := int(d.Hours() / 24)
		if days == 1 {
			return "1d ago"
		}
		return strconv.Itoa(days) + "d ago"
	}
	return t.Format("Jan 02")
}

// resumeSessionByID loads a session by ID and updates the model state.
func (m *chatModel) resumeSessionByID(id string) (tea.Model, tea.Cmd) {
	saved, err := session.Load(id)
	if err == nil {
		err = saved.CheckWorkspace(nil)
	}
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Failed to load session: " + err.Error()})
		m.viewDirty = true
		m.updateViewportContent()
		return m, nil
	}
	hydrated := sessionfeature.Hydrate(saved)
	if err := m.session.RestoreConversation(hydrated.Runtime, saved.Events); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	resumedDir := m.applyResumedSessionContext(saved)
	m.invalidateViewportCache()
	m.messages = []displayMsg{{role: "welcome", content: m.welcomeCache}}
	m.toolResultExpanded = nil
	for _, message := range hydrated.Display {
		m.messages = append(m.messages, displayFromHydrated(message))
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: formatResumedSessionBanner(saved, resumedDir)})
	m.viewDirty = true
	m.autoScroll = false
	return m, nil
}
