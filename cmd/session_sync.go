package cmd

import (
	"context"
	"fmt"
	"strings"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
)

func (m *chatModel) ensureDeferredSystemContext() {
	if m == nil || m.session == nil || m.deferredSystemContextApplied {
		return
	}

	contextBlock := strings.TrimSpace(m.deferredSystemContext)
	if contextBlock == "" && !m.deferredSystemContextReady {
		contextBlock = strings.TrimSpace(buildDeferredWorkspacePromptContext())
		m.deferredSystemContext = contextBlock
		m.deferredSystemContextReady = true
	}
	if contextBlock == "" {
		return
	}

	m.session.AppendSystemContext(contextBlock)
	m.deferredSystemContextApplied = true
}

func explicitSelection(ctx context.Context) (provider, model string) {
	if ctx == nil {
		ctx = context.Background()
	}
	return strings.TrimSpace(reflectconfig.ActiveGateway(ctx)), strings.TrimSpace(reflectconfig.ActiveModel(ctx))
}

// syncSessionFromPersistedSelection copies explicit relay provider.json
// selection into a session that has no model yet. A model that is there stays:
// it may come from the command line, and what another Reflect saves meanwhile
// is not meant for this session.
// It intentionally avoids runtime defaults so Reflect can preserve the
// "gateway selected, model still missing" setup state.
func syncSessionFromPersistedSelection(sess *engine.Session) {
	if sess != nil && strings.TrimSpace(sess.Model()) == "" {
		adoptPersistedSelection(sess)
	}
}

// adoptPersistedSelection switches a session to the saved selection.
func adoptPersistedSelection(sess *engine.Session) {
	if sess == nil || !usingRelayModel() {
		return
	}
	provider, model := explicitSelection(context.Background())

	if model != "" {
		sess.SetModel(model)
	}

	if provider != "" {
		sess.SetProvider(provider)
	}
}

func (m *chatModel) syncSessionSelection() {
	syncSessionFromPersistedSelection(m.session)
	m.applySessionModelMetadata()
}

// adoptSavedSelection switches the chat to what the user has just saved with
// /config or /model.
func (m *chatModel) adoptSavedSelection() {
	adoptPersistedSelection(m.session)
	m.applySessionModelMetadata()
}

func (m *chatModel) applySessionModelMetadata() {
	if m.session != nil {
		gw, model := m.sessionGatewayModel()
		applyLiveModelMetadata(m.session, gw, model)
	}
}

// chatSelection is what the next message uses: the model of the session, or
// else what the command line, the settings and Relay's defaults say.
func (m *chatModel) chatSelection() reflectconfig.Selection {
	if strings.TrimSpace(m.session.Model()) == "" {
		return resolveSelection(m.settings)
	}
	return reflectconfig.EffectiveSelectionWithSettings(context.Background(), m.settings, reflectconfig.SelectionOptions{
		ProviderOverride: m.session.Provider(),
		ModelOverride:    m.session.Model(),
	})
}

func (m *chatModel) bootstrapSessionForChat() error {
	if m == nil || m.session == nil || m.sessionBootstrapDone {
		return nil
	}

	if !usingRelayModel() {
		configureSessionHeavy(m.session)
		m.sessionBootstrapDone = true
		return nil
	}
	selection := m.chatSelection()
	if err := checkPrivateProvider(m.settings, selection); err != nil {
		return err
	}
	if strings.TrimSpace(selection.Provider) == "" || strings.TrimSpace(selection.Model) == "" {
		return fmt.Errorf("no model selected — open /config, go to Models, and pick one")
	}

	m.session.SetProvider(selection.Provider)
	m.session.SetModel(selection.Model)
	if err := engine.RebuildSessionTransportForSettings(context.Background(), m.settings, m.session, selection, selection.Provider); err != nil {
		return err
	}
	configureSessionHeavy(m.session)
	applyLiveModelMetadata(m.session, selection.Provider, selection.Model)
	m.sessionBootstrapDone = true
	return nil
}

func (m *chatModel) ensureSessionReadyForChat() error {
	m.syncSessionSelection()
	if err := m.bootstrapSessionForChat(); err != nil {
		return err
	}
	m.ensureDeferredSystemContext()
	return nil
}
