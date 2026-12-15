package engine

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/ambiguity"
	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// SetClarificationProvider installs a reader for settled CAPA preferences
// (loaded from taste clarification memory) used to inject resolved choices
// and suppress redundant pre-flight ambiguity pauses.
func (s *Session) SetClarificationProvider(fn func() []ambiguity.ResolvedPreference) {
	s.mu.Lock()
	s.clarificationProvider = fn
	s.mu.Unlock()
}

// SetClarificationRecorder installs a callback that persists newly settled
// user clarifications into durable CAPA memory.
func (s *Session) SetClarificationRecorder(fn func(question, answer, decision string)) {
	s.mu.Lock()
	s.clarificationRecorder = fn
	s.mu.Unlock()
	if s.tools != nil {
		s.tools.SetClarificationRecordFn(fn)
	}
}

// RecordClarification forwards a settled clarification decision to the installed
// CAPA recorder if configured.
func (s *Session) RecordClarification(question, answer, decision string) {
	s.mu.RLock()
	fn := s.clarificationRecorder
	s.mu.RUnlock()
	if fn != nil {
		fn(question, answer, decision)
	}
}

// ResolvedClarifications returns previously settled CAPA preferences when configured.
func (s *Session) ResolvedClarifications() []ambiguity.ResolvedPreference {
	s.mu.RLock()
	fn := s.clarificationProvider
	s.mu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn()
}

// HasAskUserQuestionFn reports whether the session's tool surface can present
// interactive structured questions to the user.
func (s *ToolService) HasAskUserQuestionFn() bool {
	s.executionConfigMu.RLock()
	defer s.executionConfigMu.RUnlock()
	return s.askUserQuestion != nil
}

// SetClarificationRecordFn installs the callback exposed on ToolContext for
// SpecInterviewTool and similar discovery tools.
func (s *ToolService) SetClarificationRecordFn(fn func(question, answer, decision string)) {
	s.executionConfigMu.Lock()
	s.clarificationRecordFn = fn
	s.executionConfigMu.Unlock()
}

// ClarificationRecordFn returns the configured clarification recorder callback.
func (s *ToolService) ClarificationRecordFn() func(question, answer, decision string) {
	s.executionConfigMu.RLock()
	defer s.executionConfigMu.RUnlock()
	return s.clarificationRecordFn
}

// SetUnresolvedTopics records open architectural choices flagged by the
// pre-flight ambiguity guard for blast-radius warnings on the current turn.
func (s *ToolService) SetUnresolvedTopics(topics []string) {
	s.executionConfigMu.Lock()
	s.unresolvedTopics = append([]string(nil), topics...)
	s.executionConfigMu.Unlock()
}

// UnresolvedTopics returns the current turn's unresolved ambiguity topics.
func (s *ToolService) UnresolvedTopics() []string {
	s.executionConfigMu.RLock()
	defer s.executionConfigMu.RUnlock()
	return append([]string(nil), s.unresolvedTopics...)
}

func (s *Session) applyAmbiguityAndCAPA(opts *types.ChatOptions, lastUserMsg string) {
	if opts == nil || strings.TrimSpace(lastUserMsg) == "" {
		return
	}
	resolved := s.ResolvedClarifications()
	var slug, interviewMD string
	if s.PermSvc() != nil {
		slug = strings.TrimSpace(s.PermSvc().SpecSlug())
	}
	if slug != "" {
		if dir, err := spec.SpecDirInRepo(s.WorkingDir(), slug); err == nil {
			if data, readErr := os.ReadFile(filepath.Join(dir, "interview.md")); readErr == nil { // #nosec G304 -- validated slug under .reflect/specs
				interviewMD = string(data)
			}
		}
	}

	s.mu.RLock()
	interactive := s.agentDepth == 0 && s.evalStateDir == ""
	isSubAgent := s.agentDepth > 0
	isEval := s.evalStateDir != ""
	s.mu.RUnlock()
	if interactive {
		hasAsk := (s.PermSvc() != nil && s.PermSvc().AskUserFn() != nil) ||
			(s.Tools() != nil && s.Tools().HasAskUserQuestionFn())
		interactive = hasAsk
	}

	res := ambiguity.Evaluate(ambiguity.Input{
		Prompt:      lastUserMsg,
		WorkingDir:  s.WorkingDir(),
		SpecSlug:    slug,
		InterviewMD: interviewMD,
		Resolved:    resolved,
		Interactive: interactive,
		IsSubAgent:  isSubAgent,
		IsEval:      isEval,
	})

	if len(res.MatchedResolved) > 0 {
		if block := ambiguity.FormatResolvedPreferencesBlock(res.MatchedResolved, 6); block != "" {
			if opts.System != "" {
				opts.System += "\n\n" + block
			} else {
				opts.System = block
			}
		}
	}

	// Only inject the pre-flight pause guard on the initial user-message turn
	// (before assistant/tool turns follow) so subsequent tool-loop rounds
	// do not re-trigger the prompt.
	lastMsgRole := ""
	if msgs := s.RawMessages(); len(msgs) > 0 {
		lastMsgRole = msgs[len(msgs)-1].Role
	}
	var unresolved []string
	if res.ShouldPause && lastMsgRole == "user" {
		unresolved = res.UnresolvedTopics
		if opts.System != "" {
			opts.System += "\n\n" + res.SystemHint
		} else {
			opts.System = res.SystemHint
		}
	}
	if s.Tools() != nil {
		s.Tools().SetUnresolvedTopics(unresolved)
	}
}
