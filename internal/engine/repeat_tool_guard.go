package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/tool"
)

const gentleRepeatReminder = "You are repeating the exact same tool call with identical arguments. " +
	"Carefully analyze the previous result before calling again: if the task is not complete, " +
	"try a different approach or different arguments instead of repeating the call."

// RepeatToolReminderConfig configures the DeepSeek-Harness repeat-tool-reminder
// post-execute advisor. All `*`-wildcard patterns match tool names cleanly.
type RepeatToolReminderConfig struct {
	// Thresholds lists strictly positive consecutive-repeat counts (>= 2)
	// that emit reminders. Defaults to [3, 5, 8].
	Thresholds []int `json:"thresholds,omitempty"`
	// Include restricts tracking to matching `*`-wildcard tool patterns when non-empty.
	Include []string `json:"include,omitempty"`
	// Exclude keeps matching `*`-wildcard tools transparent (neither count nor reset).
	Exclude []string `json:"exclude,omitempty"`
	// RestartCountAfter ends and resets the repeat chain without counting when a
	// matching tool completes without error (checked before Include/Exclude).
	RestartCountAfter []string `json:"restart_count_after,omitempty"`
	// ArgumentsPreviewChars caps the canonical argument preview in detailed
	// reminders. Defaults to 500 and must be >= 1 when specified.
	ArgumentsPreviewChars int `json:"arguments_preview_chars,omitempty"`
}

// DefaultRepeatToolReminderConfig returns upstream DSH defaults.
func DefaultRepeatToolReminderConfig() RepeatToolReminderConfig {
	return RepeatToolReminderConfig{
		Thresholds:            []int{3, 5, 8},
		ArgumentsPreviewChars: 500,
	}
}

type validatedRepeatConfig struct {
	thresholds        []int
	thresholdSet      map[int]bool
	include           []*regexp.Regexp
	exclude           []*regexp.Regexp
	restartCountAfter []*regexp.Regexp
	previewChars      int
}

func validateRepeatToolConfig(cfg RepeatToolReminderConfig) (validatedRepeatConfig, error) {
	thresholds := cfg.Thresholds
	if thresholds == nil {
		thresholds = []int{3, 5, 8}
	}
	if len(thresholds) == 0 {
		return validatedRepeatConfig{}, fmt.Errorf("repeat-tool-reminder: thresholds must not be empty")
	}
	seen := make(map[int]bool, len(thresholds))
	sorted := make([]int, len(thresholds))
	for i, v := range thresholds {
		if v < 2 {
			return validatedRepeatConfig{}, fmt.Errorf("repeat-tool-reminder: invalid threshold %d — must be >= 2", v)
		}
		if seen[v] {
			return validatedRepeatConfig{}, fmt.Errorf("repeat-tool-reminder: thresholds must not contain duplicates (%d)", v)
		}
		seen[v] = true
		sorted[i] = v
	}
	slices.Sort(sorted)

	preview := cfg.ArgumentsPreviewChars
	if preview == 0 {
		preview = 500
	} else if preview < 1 {
		return validatedRepeatConfig{}, fmt.Errorf("repeat-tool-reminder: invalid arguments_preview_chars %d — must be >= 1", preview)
	}

	return validatedRepeatConfig{
		thresholds:        sorted,
		thresholdSet:      seen,
		include:           compileWildcardPatterns(cfg.Include),
		exclude:           compileWildcardPatterns(cfg.Exclude),
		restartCountAfter: compileWildcardPatterns(cfg.RestartCountAfter),
		previewChars:      preview,
	}, nil
}

func compileWildcardPatterns(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pat := range patterns {
		if pat == "" {
			continue
		}
		out = append(out, wildcardToRegexp(pat))
	}
	return out
}

func wildcardToRegexp(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteByte('^')
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '*' {
			b.WriteString(".*")
			continue
		}
		b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
	}
	b.WriteByte('$')
	return regexp.MustCompile(b.String())
}

// RepeatToolGuard detects consecutive identical tool calls per session and
// enriches PostExecute outputs with progressive `<system-reminder>` nudges
// without ever blocking or rewriting tool execution.
type RepeatToolGuard struct {
	mu      sync.Mutex
	cfg     validatedRepeatConfig
	lastKey string
	count   int
}

// NewRepeatToolGuard constructs a validated RepeatToolGuard.
func NewRepeatToolGuard(cfg RepeatToolReminderConfig) (*RepeatToolGuard, error) {
	v, err := validateRepeatToolConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &RepeatToolGuard{cfg: v}, nil
}

// MustNewRepeatToolGuard builds a guard or panics if cfg is invalid.
func MustNewRepeatToolGuard(cfg RepeatToolReminderConfig) *RepeatToolGuard {
	g, err := NewRepeatToolGuard(cfg)
	if err != nil {
		panic(err)
	}
	return g
}

// Configure updates the guard configuration atomically and resets the active chain.
func (g *RepeatToolGuard) Configure(cfg RepeatToolReminderConfig) error {
	v, err := validateRepeatToolConfig(cfg)
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.cfg = v
	g.lastKey = ""
	g.count = 0
	g.mu.Unlock()
	return nil
}

// Reset clears the consecutive-repeat chain (e.g. on user interjection).
func (g *RepeatToolGuard) Reset() {
	g.mu.Lock()
	g.lastKey = ""
	g.count = 0
	g.mu.Unlock()
}

// Interceptor returns the StagePostExecute middleware attaching repeat nudges
// when consecutive threshold counts are hit.
func (g *RepeatToolGuard) Interceptor() tool.InterceptFn {
	return tool.InterceptFn(func(ctx context.Context, req tool.ToolRequest, res *tool.ToolResult, next func() error) error {
		reminder := ""
		if res != nil {
			reminder = g.observe(req.Call.Name, req.Call.Arguments, res.IsError)
		}
		err := next()
		if reminder != "" && res != nil {
			tag := "<system-reminder>\n" + reminder + "\n</system-reminder>"
			if res.Output == "" {
				res.Output = tag
			} else {
				res.Output = res.Output + "\n\n" + tag
			}
		}
		return err
	})
}

func (g *RepeatToolGuard) observe(rawName string, args map[string]interface{}, isError bool) string {
	g.mu.Lock()
	defer g.mu.Unlock()

	canonName := canonicalToolName(rawName)
	if !isError && matchesAnyWildcard(g.cfg.restartCountAfter, rawName, canonName) {
		g.lastKey = ""
		g.count = 0
		return ""
	}
	if len(g.cfg.include) > 0 && !matchesAnyWildcard(g.cfg.include, rawName, canonName) {
		return ""
	}
	if matchesAnyWildcard(g.cfg.exclude, rawName, canonName) {
		return ""
	}

	canonArgs := canonicalJSONString(args)
	key := canonName + "\x00" + canonArgs
	if g.lastKey == key {
		g.count++
	} else {
		g.lastKey = key
		g.count = 1
	}
	if !g.cfg.thresholdSet[g.count] {
		return ""
	}
	if g.count == g.cfg.thresholds[0] {
		return gentleRepeatReminder
	}
	return detailedRepeatReminder(canonName, g.count, previewCanonicalArgs(canonArgs, g.cfg.previewChars))
}

func matchesAnyWildcard(patterns []*regexp.Regexp, names ...string) bool {
	for _, pat := range patterns {
		for _, n := range names {
			if n != "" && pat.MatchString(n) {
				return true
			}
		}
	}
	return false
}

func detailedRepeatReminder(toolName string, count int, preview string) string {
	return "Repeated tool call detected:\n" +
		"- tool: " + toolName + "\n" +
		"- consecutive_calls: " + strconv.Itoa(count) + "\n" +
		"- arguments: " + preview + "\n" +
		"The repeated calls are not making progress. Do not call this tool with these exact arguments again. " +
		"Inspect the latest result and choose a different action, different arguments, or finish the task if enough evidence has been gathered."
}

func previewCanonicalArgs(canonical string, capChars int) string {
	runes := []rune(canonical)
	if len(runes) <= capChars {
		return canonical
	}
	return fmt.Sprintf("%s… (+%d more chars)", string(runes[:capChars]), len(runes)-capChars)
}

func canonicalJSONString(v interface{}) string {
	normalized := sortJSONValue(v)
	b, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func sortJSONValue(v interface{}) interface{} {
	switch x := v.(type) {
	case nil:
		return map[string]interface{}{}
	case map[string]interface{}:
		out := make(map[string]interface{}, len(x))
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out[k] = sortJSONValue(x[k])
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, elem := range x {
			out[i] = sortJSONValue(elem)
		}
		return out
	default:
		return v
	}
}
