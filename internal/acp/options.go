package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

// Model is a model that sessions can use.
type Model struct {
	Provider string
	ID       string
	// CanonicalID is another name of the model, if it has one.
	CanonicalID string
	// Name, ProviderName and Description are for people.
	Name         string
	ProviderName string
	Description  string
}

func (m Model) value() string { return m.Provider + "/" + m.ID }

// ModelSource lists the models of the configured providers, and switches
// sessions between them.
type ModelSource interface {
	Models(ctx context.Context) ([]Model, error)
	// Use makes sess send its requests to a model. It fails, and changes
	// nothing, when the provider isn't configured.
	Use(sess *engine.Session, provider, model string) error
}

// SetModelSource lets clients choose the model of a session. Without it each
// session keeps the configured one.
func (s *Server) SetModelSource(models ModelSource) { s.models = models }

// The configuration options of a session.
const (
	optionMode      = "mode"
	optionModel     = "model"
	optionApprovals = "approvals"
)

func selectOption(id, name, description, category, current string, options []any) map[string]any {
	return map[string]any{
		"id": id, "name": name, "description": description, "category": category,
		"type": "select", "currentValue": current, "options": options,
	}
}

func optionValue(value, name, description string) map[string]any {
	option := map[string]any{"value": value, "name": name}
	if description != "" {
		option["description"] = description
	}
	return option
}

// workModes are the modes a client can choose.
var workModes = []struct{ id, name, description string }{
	{"plan", "Plan", "Explore and plan without changing files"},
	{"act", "Act", "Make changes, asking for permission where needed"},
	{"review", "Review", "Review code without changing files"},
}

// approvalLevels are the values of the approvals option.
var approvalLevels = []struct {
	level             safety.AutonomyLevel
	name, description string
}{
	{safety.AutonomyManual, "Manual", "Ask before every tool call"},
	{safety.AutonomySemiAuto, "Semi-auto", "Ask before anything but reads, edits in the workspace and harmless commands"},
	{safety.AutonomyYOLO, "YOLO", "Ask only about tools from MCP servers. Dangerous commands stay blocked"},
}

// configOptions is ACP v1's list of a session's options, the most important
// first.
func (s *Server) configOptions(as *acpSession) []any {
	var modes, approvals []any
	for _, m := range workModes {
		modes = append(modes, optionValue(m.id, m.name, m.description))
	}
	for _, a := range approvalLevels {
		approvals = append(approvals, optionValue(a.level.String(), a.name, a.description))
	}
	options := []any{
		selectOption(optionMode, "Mode", "What Reflect may do in this session", "mode", string(as.sess.WorkMode()), modes),
	}
	if option := s.modelOption(as); option != nil {
		options = append(options, option)
	}
	return append(options,
		selectOption(optionApprovals, "Approvals", "When Reflect asks before it runs a tool", "_approvals", as.sess.PermSvc().RuntimeState().Autonomy.String(), approvals))
}

// modelOption lists the models, by provider when there are several. It is nil
// when there is nothing to choose from.
func (s *Server) modelOption(as *acpSession) map[string]any {
	if s.models == nil {
		return nil
	}
	models, _ := s.models.Models(context.Background())
	current := s.currentModel(as, models)
	if !slices.ContainsFunc(models, func(m Model) bool { return m.value() == current.value() }) {
		if len(models) == 0 && current.ID == "" {
			return nil
		}
		models = append([]Model{current}, models...)
	}
	var providers []string
	names, choices := map[string]string{}, map[string][]any{}
	for _, m := range models {
		if choices[m.Provider] == nil {
			providers = append(providers, m.Provider)
			names[m.Provider] = nonEmpty(m.ProviderName, m.Provider, "Other")
		}
		choices[m.Provider] = append(choices[m.Provider], optionValue(m.value(), nonEmpty(m.Name, m.ID, "Not configured"), m.Description))
	}
	options := choices[providers[0]]
	if len(providers) > 1 {
		options = nil
		for _, id := range providers {
			options = append(options, map[string]any{"group": id, "name": names[id], "options": choices[id]})
		}
	}
	return selectOption(optionModel, "Model", "The model that answers in this session", "model", current.value(), options)
}

func nonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// currentModel is the model the next prompt goes to.
func (s *Server) currentModel(as *acpSession, models []Model) Model {
	s.mu.Lock()
	next := as.nextModel
	s.mu.Unlock()
	if next != nil {
		return *next
	}
	provider, id := as.sess.Provider(), as.sess.Model()
	for _, m := range models {
		if m.Provider == provider && (m.ID == id || (m.CanonicalID != "" && m.CanonicalID == id)) {
			return m
		}
	}
	return Model{Provider: provider, ID: id}
}

type setConfigParams struct {
	SessionID string          `json:"sessionId"`
	ConfigID  string          `json:"configId"`
	Value     json.RawMessage `json:"value"`
}

// handleSetConfigOption changes one option and returns them all: changing one
// can change others.
func (s *Server) handleSetConfigOption(msg rpcMessage) {
	var p setConfigParams
	var value string
	if json.Unmarshal(msg.Params, &p) != nil || json.Unmarshal(p.Value, &value) != nil {
		s.writeError(msg.ID, errCodeInvalidParams, "a sessionId, a configId and a value from its list are required")
		return
	}
	as := s.lookupSession(p.SessionID)
	if as == nil {
		s.writeUnknownSession(msg.ID, p.SessionID)
		return
	}
	mode := as.sess.WorkMode()
	if err := s.setOption(as, p.ConfigID, value); err != nil {
		code := errCodeInternal
		if errors.Is(err, errInvalidOption) {
			code = errCodeInvalidParams
		}
		s.writeError(msg.ID, code, err.Error())
		return
	}
	s.reply(msg.ID, map[string]any{"configOptions": s.configOptions(as)})
	if now := as.sess.WorkMode(); now != mode {
		s.modeChanged(p.SessionID, now)
	}
}

var errInvalidOption = errors.New("invalid option")

func (s *Server) setOption(as *acpSession, id, value string) error {
	switch id {
	case optionMode:
		return s.setMode(as, engine.WorkMode(value))
	case optionApprovals:
		for _, a := range approvalLevels {
			if a.level.String() == value {
				as.sess.PermSvc().SetBoundedAutonomy(a.level)
				return nil
			}
		}
	case optionModel:
		if s.models != nil {
			return s.setModel(as, value)
		}
	default:
		return fmt.Errorf("%w: there is no option %q", errInvalidOption, id)
	}
	return fmt.Errorf("%w: %q is not a value of %q", errInvalidOption, value, id)
}

// setMode switches the work mode, also while a turn runs.
func (s *Server) setMode(as *acpSession, mode engine.WorkMode) error {
	old := as.sess.WorkMode()
	if err := as.sess.SetWorkMode(mode); err != nil {
		return fmt.Errorf("%w: %w", errInvalidOption, err)
	}
	if err := as.persist(); err != nil {
		_ = as.sess.SetWorkMode(old)
		return fmt.Errorf("save session mode: %w", err)
	}
	return nil
}

func (s *Server) modeChanged(sessionID string, mode engine.WorkMode) {
	s.sessionUpdate(sessionID, map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": string(mode)})
}

func (s *Server) optionsChanged(sessionID string, as *acpSession) {
	s.sessionUpdate(sessionID, map[string]any{"sessionUpdate": "config_option_update", "configOptions": s.configOptions(as)})
}

// setModel switches the model of a session. A running turn finishes with the
// one it started with.
func (s *Server) setModel(as *acpSession, value string) error {
	models, err := s.models.Models(context.Background())
	if err != nil {
		return fmt.Errorf("list models: %w", err)
	}
	i := slices.IndexFunc(models, func(m Model) bool { return m.value() == value })
	if i < 0 {
		if value == s.currentModel(as, models).value() {
			return nil
		}
		return fmt.Errorf("%w: %q is not a model of a configured provider", errInvalidOption, value)
	}
	s.mu.Lock()
	if as.cancel != nil {
		as.nextModel = &models[i]
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	return s.useModel(as, models[i])
}

// useModel makes an idle session use m, now and when it is opened again.
func (s *Server) useModel(as *acpSession, m Model) error {
	if err := s.models.Use(as.sess, m.Provider, m.ID); err != nil {
		return err
	}
	as.mu.Lock()
	as.modelErr = nil
	if as.record != nil {
		as.record.ModelChosen = true
	}
	as.mu.Unlock()
	return as.persist()
}

// restoreModel returns a session to the model chosen for it. When that model
// is gone the session stays usable for reading, but it answers no prompt until
// the user chooses again: a private model must not be replaced by another
// provider's without asking.
func (s *Server) restoreModel(as *acpSession, provider, model string) {
	if s.models == nil {
		return
	}
	if err := s.models.Use(as.sess, provider, model); err != nil {
		as.sess.SetProvider(provider)
		as.sess.SetModel(model)
		as.modelErr = fmt.Errorf("this session uses %s, which is not available: %w. Choose another model to continue", strings.Trim(provider+"/"+model, "/"), err)
	}
}
