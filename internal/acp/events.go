package acp

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

// EventPage holds journal events ordered by sequence. Pass Next as the next after value.
type EventPage struct {
	Events []eventlog.WireEvent `json:"events"`
	Next   uint64               `json:"next"`
	More   bool                 `json:"more"`
}

type eventParams struct {
	WaitMillis int    `json:"waitMillis,omitempty"`
	SessionID  string `json:"sessionId"`
	After      uint64 `json:"after"`
	Limit      int    `json:"limit"`
}

func (s *Server) handleEvents(msg rpcMessage) {
	var p eventParams
	if json.Unmarshal(msg.Params, &p) != nil || p.Limit < 0 || p.Limit > 256 {
		s.writeError(msg.ID, errCodeInvalidParams, "limit must be between 0 and 256")
		return
	}
	as := s.lookupSession(p.SessionID)
	if as == nil {
		s.writeError(msg.ID, errCodeInvalidParams, "unknown sessionId")
		return
	}
	s.reply(msg.ID, eventPage(as, p))
}

func eventPage(as *acpSession, p eventParams) EventPage {
	if p.Limit == 0 {
		p.Limit = 64
	}
	events := as.sess.JournalWire()
	start := sort.Search(len(events), func(i int) bool { return events[i].Seq > p.After })
	end := start + min(len(events)-start, p.Limit)
	page := EventPage{Events: events[start:end], More: end < len(events), Next: p.After}
	if page.Events == nil {
		page.Events = []eventlog.WireEvent{}
	}
	if end > start {
		page.Next = events[end-1].Seq
	}
	return page
}

// Events reads the next page of durable events from a loaded session.
func (c *Client) Events(ctx context.Context, id string, after uint64, limit int) (EventPage, error) {
	var page EventPage
	err := c.sessionRequest(ctx, "session/events", eventParams{SessionID: id, After: after, Limit: limit}, &page)
	return page, err
}

// WatchEvents waits up to the requested duration for durable events after the
// given cursor. A timeout returns an empty page with the same cursor.
func (c *Client) WatchEvents(ctx context.Context, id string, after uint64, limit int, wait time.Duration) (EventPage, error) {
	var page EventPage
	err := c.sessionRequest(ctx, "session/watchEvents", eventParams{SessionID: id, After: after, Limit: limit, WaitMillis: int(wait.Milliseconds())}, &page)
	return page, err
}

func (s *Server) handleWatchEvents(ctx context.Context, msg rpcMessage) {
	var p eventParams
	if json.Unmarshal(msg.Params, &p) != nil || p.WaitMillis < 0 || p.WaitMillis > 30000 || p.Limit < 0 || p.Limit > 256 {
		s.writeError(msg.ID, errCodeInvalidParams, "waitMillis must be 0..30000 and limit must be 0..256")
		return
	}
	timer := time.NewTimer(time.Duration(p.WaitMillis) * time.Millisecond)
	defer timer.Stop()
	for {
		as := s.lookupSession(p.SessionID)
		if as == nil {
			s.writeError(msg.ID, errCodeInvalidParams, "unknown sessionId")
			return
		}
		change := as.sess.Persistence().Journal().Changed()
		page := eventPage(as, p)
		if len(page.Events) > 0 || p.WaitMillis == 0 {
			s.reply(msg.ID, page)
			return
		}
		select {
		case <-change:
		case <-as.retired:
		case <-ctx.Done():
			return
		case <-s.disconnected:
			return
		case <-timer.C:
			s.reply(msg.ID, page)
			return
		}
	}
}
