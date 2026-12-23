package daemon

import (
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/GrayCodeAI/reflect/internal/stats"
)

// handleStats handles GET /v1/stats — get aggregated usage statistics.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	// Parse ?days=30 query param (default 30)
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			days = parsed
		}
	}

	report, err := stats.Collect(days)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{
			Error:   "failed to load analytics",
			Code:    "internal_error",
			Details: err.Error(),
		})
		return
	}
	models := make([]ModelStatResp, 0, len(report.Models))
	for _, name := range slices.Sorted(maps.Keys(report.Models)) {
		m := report.Models[name]
		models = append(models, ModelStatResp{Model: name, Requests: m.Requests, CostUSD: m.CostUSD, Unpriced: m.Unpriced})
	}
	writeJSON(w, http.StatusOK, StatsResponse{
		TotalSessions:  report.TotalSessions,
		TotalMessages:  report.TotalMessages,
		TotalToolCalls: report.TotalToolCalls,
		TotalCostUSD:   report.TotalCostUSD,
		Unpriced:       report.Unpriced,
		ActiveDays:     report.ActiveDays,
		Models:         models,
	})
}
