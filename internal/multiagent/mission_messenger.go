package mission

import "fmt"

// Mission messenger wiring (P0-5): the mission's single inter-agent bus
// is FamilyMessenger. Workers report start/complete/failure (and
// pre-claim blocks / post-completion overlaps) to the parent through
// it, and the parent sends each worker a dispatch notice. Delivery is
// scoped to the mission family graph (parent/child/sibling) and bounded
// by the messenger's existing per-destination pending caps and token-
// bucket rate limits; sends are best-effort (a rate-limited drop never
// fails a worker — the feature state on the Mission is the record).

// ParentAgentID is the family-messenger identity of the orchestrating
// parent for this mission.
func (m *Mission) ParentAgentID() string {
	if m.ID != "" {
		return "mission-parent:" + m.ID
	}
	return "mission-parent"
}

// defaultMissionMessengerConfig sizes the per-destination buckets for a
// mission: every worker reports to the same parent destination, so the
// single-agent defaults (capacity 3) would drop lifecycle notices from
// a parallel wave. The caps still bound each destination.
func defaultMissionMessengerConfig() FamilyMessengerConfig {
	return FamilyMessengerConfig{
		MaxPendingPerAgent: 64,
		RefillPerSec:       5,
		Capacity:           16,
	}
}

// ensureMessenger returns the mission's messenger, creating it from
// Config.Messenger when injected or with mission defaults otherwise.
func (m *Mission) ensureMessenger() *FamilyMessenger {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.messenger != nil {
		return m.messenger
	}
	if m.Config.Messenger != nil {
		m.messenger = m.Config.Messenger
	} else {
		m.messenger = NewFamilyMessenger(defaultMissionMessengerConfig())
	}
	return m.messenger
}

// Messenger returns the mission's family messenger (creating the
// default one if the mission has not run yet).
func (m *Mission) Messenger() *FamilyMessenger { return m.ensureMessenger() }

// ReceiveParentMessages drains pending messages addressed to the
// mission parent (worker lifecycle notices).
func (m *Mission) ReceiveParentMessages() []FamilyMessage {
	return m.ensureMessenger().Receive(m.ParentAgentID())
}

// registerFamily records parent/child/sibling links for one feature set.
func (m *Mission) registerFamily(features []*Feature) {
	messenger := m.ensureMessenger()
	parentID := m.ParentAgentID()
	ids := make([]string, 0, len(features))
	for _, feat := range features {
		ids = append(ids, feat.ID)
	}
	messenger.Register(parentID, FamilyLinks{Children: append([]string(nil), ids...)})
	for _, feat := range features {
		siblings := make([]string, 0, len(ids))
		for _, id := range ids {
			if id != feat.ID {
				siblings = append(siblings, id)
			}
		}
		messenger.Register(feat.ID, FamilyLinks{Parent: parentID, Siblings: siblings})
	}
}

// notifyParent sends a best-effort lifecycle notice from a worker to
// the parent. Rate-limit/pending-cap drops are silent by design.
func (m *Mission) notifyParent(from, content string) {
	m.ensureMessenger().Send(from, m.ParentAgentID(), content)
}

// notifyWorker sends a best-effort notice from the parent to a worker.
func (m *Mission) notifyWorker(to, content string) {
	m.ensureMessenger().Send(m.ParentAgentID(), to, content)
}

func dispatchMessage(feat *Feature) string {
	content := fmt.Sprintf("dispatch: feature %s", feat.ID)
	if len(feat.DeclaredPaths) > 0 {
		content += fmt.Sprintf(" declared_paths=%v", feat.DeclaredPaths)
	}
	return content
}
