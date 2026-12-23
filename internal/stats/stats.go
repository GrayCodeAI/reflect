// Package stats sums up what the saved sessions and the usage ledger know.
package stats

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

// Report is the use of Reflect over some days. Requests and costs come from
// the ledger, which also has them for sessions that are deleted since.
type Report struct {
	Period         string  `json:"period"`
	TotalSessions  int     `json:"total_sessions"`
	TotalMessages  int     `json:"total_messages"`
	TotalToolCalls int     `json:"total_tool_calls"`
	TotalCostUSD   float64 `json:"total_cost_usd"`
	// Unpriced means that the costs lack requests to models without a listed
	// price.
	Unpriced          bool             `json:"unpriced,omitempty"`
	ActiveDays        int              `json:"active_days"`
	AvgCostPerSession float64          `json:"avg_cost_per_session"`
	AvgCostPerDay     float64          `json:"avg_cost_per_day"`
	Models            map[string]Model `json:"models,omitempty"`
	TopTools          []Tool           `json:"top_tools,omitempty"`
	DailyBreakdown    []Day            `json:"daily_breakdown,omitempty"`
}

// Model is the use of one model.
type Model struct {
	Requests int     `json:"requests"`
	Messages int     `json:"messages"`
	CostUSD  float64 `json:"cost_usd"`
	Unpriced bool    `json:"unpriced,omitempty"`
}

// Tool is how often a tool was called.
type Tool struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Day is what happened on one day. A session counts on the day of its last
// change.
type Day struct {
	Date     string  `json:"date"`
	Sessions int     `json:"sessions"`
	Cost     float64 `json:"cost"`
}

// Empty reports whether nothing was recorded.
func (r *Report) Empty() bool { return r.TotalSessions == 0 && r.ActiveDays == 0 }

// Collect reports on the given number of days until now.
func Collect(days int) (*Report, error) {
	since := time.Now().AddDate(0, 0, -days)
	entries, err := session.List()
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	requests, err := usage.Read()
	if err != nil {
		return nil, err
	}

	r := &Report{Period: fmt.Sprintf("last %d days", days), Models: map[string]Model{}}
	tools, daily := map[string]int{}, map[string]Day{}
	for _, e := range entries {
		if e.UpdatedAt.Before(since) {
			continue
		}
		s, err := session.Load(e.ID)
		if err != nil {
			continue // one damaged session doesn't hide the others
		}
		r.TotalSessions++
		r.TotalMessages += len(s.Messages)
		m := r.Models[s.Model]
		m.Messages += len(s.Messages)
		r.Models[s.Model] = m
		for _, msg := range s.Messages {
			for _, call := range msg.ToolUse {
				tools[call.Name]++
				r.TotalToolCalls++
			}
		}
		date := e.UpdatedAt.Local().Format(time.DateOnly)
		day := daily[date]
		day.Sessions++
		daily[date] = day
	}
	for _, q := range requests {
		at := time.UnixMilli(q.CreatedAtMS)
		if at.Before(since) {
			continue
		}
		m := r.Models[q.Model]
		m.Requests++
		m.CostUSD += q.TotalCost
		m.Unpriced = m.Unpriced || q.Unpriced
		r.Models[q.Model] = m
		r.TotalCostUSD += q.TotalCost
		r.Unpriced = r.Unpriced || q.Unpriced
		date := at.Format(time.DateOnly)
		day := daily[date]
		day.Cost += q.TotalCost
		daily[date] = day
	}

	r.ActiveDays = len(daily)
	if r.TotalSessions > 0 {
		r.AvgCostPerSession = r.TotalCostUSD / float64(r.TotalSessions)
	}
	if r.ActiveDays > 0 {
		r.AvgCostPerDay = r.TotalCostUSD / float64(r.ActiveDays)
	}
	for name, count := range tools {
		r.TopTools = append(r.TopTools, Tool{Name: name, Count: count})
	}
	slices.SortFunc(r.TopTools, func(a, b Tool) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	for date, day := range daily {
		day.Date = date
		r.DailyBreakdown = append(r.DailyBreakdown, day)
	}
	slices.SortFunc(r.DailyBreakdown, func(a, b Day) int { return cmp.Compare(a.Date, b.Date) })
	return r, nil
}
