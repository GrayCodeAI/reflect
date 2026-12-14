package engine

import (
	"fmt"
	"runtime"
	"strings"
	"time"
)

// LatestReminderConfig configures opt-in user-turn reminder metadata
// ported from DeepSeek-Harness context/latest-reminder.
type LatestReminderConfig struct {
	Enabled  bool
	Language string // e.g. "English", "Chinese"
	TimeZone string
}

// RenderLatestReminder formats a sanitized `<system-reminder>` containing
// current local/configured date, weekday, platform, and response language.
func RenderLatestReminder(cfg LatestReminderConfig, now time.Time) (string, error) {
	if !cfg.Enabled {
		return "", nil
	}
	loc := time.Local
	if tz := strings.TrimSpace(cfg.TimeZone); tz != "" {
		loaded, err := time.LoadLocation(tz)
		if err != nil {
			return "", fmt.Errorf("latest-reminder: invalid timezone %q: %w", tz, err)
		}
		loc = loaded
	}
	lang := strings.TrimSpace(cfg.Language)
	if lang == "" {
		lang = "English"
	}
	t := now.In(loc)
	body := fmt.Sprintf("Today is %s (%s). Host OS: %s/%s. Preferred language: %s.",
		t.Format("2006-01-02"), t.Weekday().String(), runtime.GOOS, runtime.GOARCH, lang)
	return "<system-reminder>\n" + body + "\n</system-reminder>", nil
}
