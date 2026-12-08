package session

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

// WorkspaceIdentity is the operator-selected SSH alias and the opaque checkout
// identity attested by its authenticated subsystem. Nil denotes a local session.
type WorkspaceIdentity struct {
	Host string `json:"host"`
	Root string `json:"root"`
}

func (s *Session) readWorkspace(meta map[string]any) error {
	raw, ok := meta["remote_workspace"]
	if !ok {
		return nil
	}
	fields, ok := raw.(map[string]any)
	if !ok {
		return errors.New("invalid remote workspace in session header")
	}
	pin := &WorkspaceIdentity{Host: asString(fields["host"]), Root: asString(fields["root"])}
	if pin.Host == "" || pin.Root == "" {
		return errors.New("incomplete remote workspace in session header")
	}
	s.RemoteWorkspace = pin
	return nil
}

// CheckWorkspace must succeed before a frontend uses a recovered conversation.
// Older metadata-less conversations can resume locally. An old transcript with
// remote tools in its request header or calls lacks a trustworthy checkout.
func (s *Session) CheckWorkspace(current *WorkspaceIdentity) error {
	if s.RemoteWorkspace != nil || current != nil {
		if s.RemoteWorkspace == nil || current == nil || current.Host == "" || current.Root == "" || *s.RemoteWorkspace != *current {
			return errors.New("session belongs to a different workspace; select its original SSH host and checkout, or start a new session")
		}
		return nil
	}
	isRemote := func(name string) bool {
		switch name {
		case "RemoteList", "RemoteRead", "RemoteWrite", "RemoteRun":
			return true
		}
		return false
	}
	missing := errors.New("this session used SSH tools without a saved workspace identity; start a new session")
	for _, m := range s.Messages {
		for _, call := range m.ToolUse {
			if isRemote(call.Name) {
				return missing
			}
		}
	}
	for _, ev := range s.Events {
		switch ev.Type {
		case eventlog.RequestHeader:
			var header eventlog.RequestHeaderFact
			if json.Unmarshal(ev.Data, &header) == nil && slices.ContainsFunc(header.Tools, isRemote) {
				return missing
			}
		case eventlog.ToolCall:
			var call struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(ev.Data, &call) == nil && isRemote(call.Name) {
				return missing
			}
		}
	}
	return nil
}
