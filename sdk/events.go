package sdk

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"time"
)

var errFollowStopped = errors.New("event follower stopped")

type eventFollow struct {
	stop context.CancelCauseFunc
}

// FollowEvents replays journal events newer than the supplied cursor and waits for
// appends. Persist the Seq of each successfully processed event as a resume
// cursor. A limit of zero uses the server's default page size. Breaking out
// of the range stops reading. Canceling ctx yields ctx.Err(). Releasing the
// session or closing this client ends the sequence normally.
func (c *Client) FollowEvents(ctx context.Context, id string, after uint64, limit int) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		if id == "" || limit < 0 || limit > 256 {
			yield(Event{}, errors.New("a session ID and a page size between 0 and 256 are required"))
			return
		}
		followCtx, cancel := context.WithCancelCause(ctx)
		sub := &eventFollow{stop: cancel}
		c.mu.Lock()
		if c.closed || c.releasing[id] {
			c.mu.Unlock()
			cancel(errFollowStopped)
			return
		}
		if c.followers == nil {
			c.followers = make(map[string]map[*eventFollow]struct{})
		}
		if c.followers[id] == nil {
			c.followers[id] = make(map[*eventFollow]struct{})
		}
		c.followers[id][sub] = struct{}{}
		c.mu.Unlock()
		defer func() {
			cancel(errFollowStopped)
			c.mu.Lock()
			defer c.mu.Unlock()
			delete(c.followers[id], sub)
			if len(c.followers[id]) == 0 {
				delete(c.followers, id)
			}
		}()

		cursor := after
		for {
			page, err := c.WatchEvents(followCtx, id, cursor, limit, time.Second)
			if followCtx.Err() != nil {
				if !errors.Is(context.Cause(followCtx), errFollowStopped) {
					yield(Event{}, followCtx.Err())
				}
				return
			}
			if err == nil {
				err = validateEventPage(page, cursor)
			}
			if err != nil {
				yield(Event{}, err)
				return
			}
			for _, ev := range page.Events {
				if followCtx.Err() != nil {
					break
				}
				if !yield(ev, nil) {
					return
				}
				cursor = ev.Seq
			}
		}
	}
}

// Called with c.mu held. The iterator unregisters itself when it exits.
func (c *Client) stopFollowers(id string) {
	for follower := range c.followers[id] {
		follower.stop(errFollowStopped)
	}
	delete(c.followers, id)
}

func validateEventPage(page EventPage, after uint64) error {
	cursor := after
	for _, ev := range page.Events {
		if ev.Seq <= cursor {
			return fmt.Errorf("journal event %d does not follow cursor %d", ev.Seq, cursor)
		}
		cursor = ev.Seq
	}
	if page.Next != cursor || (page.More && len(page.Events) == 0) {
		return fmt.Errorf("inconsistent journal page at cursor %d", after)
	}
	return nil
}
