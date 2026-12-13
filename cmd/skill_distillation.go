package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/lifecycle"
	"github.com/GrayCodeAI/reflect/internal/intelligence/memory"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// skill_distillation wiring (top20 follow-up, see
// docs/plans/top20-followup-skillstore.md).
//
// Distillation is opt-in (settings.skill_distillation, default OFF) and
// stays approval-gated exactly as the lifecycle adapter promises:
// SkillDistillerAdapter always calls plugin.SaveNewSkillGated with
// RequireApproval=true, so a lint-clean skill activates only on an
// explicit approver "yes" and every other outcome (deny, approver
// error, no approver) lands as an inert quarantine draft. Firing is
// cost-bounded by the lifecycle complexity threshold (successful
// sessions with files+tools >= complexityThreshold) plus the output
// and wall-clock caps on the one-off chat call below.
const (
	// skillDistillationMaxTokens caps the single distillation call.
	skillDistillationMaxTokens = 2048
	// skillDistillationChatTimeout bounds the single distillation call.
	skillDistillationChatTimeout = 2 * time.Minute
	// skillApprovalPreviewRunes bounds how much of the candidate skill
	// is shown in the approval question.
	skillApprovalPreviewRunes = 600
)

// skillDistillationStore constructs the gated SkillStore for production
// SessionLifecycle wiring. It returns nil when skill distillation is
// disabled, so the lifecycle behaves exactly as before (no store, no
// LLM call, no writes). A nil chat falls back to the session's one-off
// (non-streaming) chat call, mirroring `skills create`; a nil approver
// is passed through untouched, which SaveNewSkillGated fails closed
// (quarantine, never active).
func skillDistillationStore(sess *engine.Session, settings reflectconfig.Settings, approve plugin.SkillApprovalFunc, chat func(prompt string) (string, error)) lifecycle.SkillStoreInterface {
	if !settings.SkillDistillationEnabled() {
		return nil
	}
	if chat == nil {
		chat = skillDistillerChat(sess)
	}
	if chat == nil {
		return nil
	}
	return &lifecycle.SkillDistillerAdapter{
		SD:      &memory.SkillDistiller{},
		Chat:    chat,
		Approve: approve,
	}
}

// skillDistillerChat adapts the session's ChatClient to the adapter's
// prompt->response seam. It is a single bounded non-streaming call (not
// Stream), so it cannot re-enter the agent loop or Finalize.
func skillDistillerChat(sess *engine.Session) func(prompt string) (string, error) {
	if sess == nil {
		return nil
	}
	return func(prompt string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), skillDistillationChatTimeout)
		defer cancel()
		resp, err := sess.Chat(ctx, []types.RelayMessage{
			{Role: "user", Content: prompt},
		}, types.ChatOptions{Model: sess.Model(), MaxTokens: skillDistillationMaxTokens})
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", fmt.Errorf("skill distillation: empty model response")
		}
		return resp.Content, nil
	}
}

// skillApprovalFromAskUser builds the production approver from the
// session's interactive AskUser callback, resolved at decision time
// (the TUI and print hosts wire AskUserFn after session construction,
// while distillation runs at Finalize). Deny-by-default: no AskUserFn
// (headless batch/daemon/ACP), an approver error, or any answer other
// than y/yes denies, and SaveNewSkillGated quarantines the draft. The
// autonomy/YOLO level never skips this gate — only a human answer
// through the interactive surface activates a distilled skill.
func skillApprovalFromAskUser(sess *engine.Session) plugin.SkillApprovalFunc {
	return func(req plugin.SkillApprovalRequest) (bool, error) {
		if sess == nil || sess.PermSvc() == nil {
			return false, nil
		}
		ask := sess.PermSvc().AskUserFn()
		if ask == nil {
			return false, nil
		}
		answer, err := ask(skillApprovalQuestion(req))
		if err != nil {
			return false, nil
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "y", "yes":
			return true, nil
		default:
			return false, nil
		}
	}
}

func skillApprovalQuestion(req plugin.SkillApprovalRequest) string {
	preview := []rune(strings.TrimSpace(req.Content))
	if len(preview) > skillApprovalPreviewRunes {
		preview = append(preview[:skillApprovalPreviewRunes], '…')
	}
	return fmt.Sprintf(
		"Activate distilled skill %q [%s]? It becomes active for future sessions.\n%s\nAnswer y to approve; anything else denies and quarantines the draft.",
		req.Name, req.Source, string(preview),
	)
}
