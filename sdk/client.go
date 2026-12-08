// Package sdk drives Reflect over its native ACP stdio interface.
package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/acp"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

type (
	Transport         = acp.Client
	PermissionRequest = acp.PermissionRequest
	Question          = acp.Question
	PromptResult      = acp.PromptResult
	ContentBlock      = acp.AcpContentBlock
	SessionStatus     = acp.SessionStatus
	SessionSummary    = acp.SessionSummary
	LoadSessionResult = acp.LoadSessionResult
	Event             = eventlog.WireEvent
	EventPage         = acp.EventPage
)

// Options configures a child Reflect process. Env adds or overrides its inherited environment.
// Update receives notifications in wire order and must return before the next message can be read.
type Options struct {
	// MaxQueuedPrompts limits waiting prompts per session, excluding its active turn. Zero uses 64.
	MaxQueuedPrompts int
	Executable       string
	Profile          string
	Presets          []string
	Patches          []string
	Env              []string
	HandshakeTimeout time.Duration
	AnswerChoices    func(sessionID string, question Question) (string, error)
	Update           func(sessionID string, update json.RawMessage)
	Approve          func(PermissionRequest) (bool, error)
	Answer           func(sessionID, question string) (string, error)
}

// Client owns one Reflect subprocess and the prompt queue for each of its sessions.
type Client struct {
	*Transport
	mu        sync.Mutex
	queues    map[string]*sessionQueue
	maxQueued int
	releasing map[string]bool
	followers map[string]map[*eventFollow]struct{}
	closed    bool
	stop      context.CancelFunc
	lifetime  context.Context
}

// Launch starts the executable directly. The context bounds startup. Close releases the process.
func Launch(ctx context.Context, opt Options) (*Client, error) {
	if opt.MaxQueuedPrompts < 0 {
		return nil, errors.New("MaxQueuedPrompts must be nonnegative")
	}
	exe := opt.Executable
	if exe == "" {
		exe = "reflect"
	}
	var args []string
	if opt.Profile != "" {
		args = append(args, "--profile", opt.Profile)
	}
	for _, preset := range opt.Presets {
		args = append(args, "--preset", preset)
	}
	for _, patch := range opt.Patches {
		args = append(args, "--patch", patch)
	}
	args = append(args, "acp")
	opts := []acp.ClientOption{acp.WithEnv(opt.Env), acp.WithOnUpdate(opt.Update), acp.WithOnPermissionRequest(opt.Approve), acp.WithOnQuestion(opt.Answer), acp.WithOnStructuredQuestion(opt.AnswerChoices)}
	if opt.HandshakeTimeout > 0 {
		opts = append(opts, acp.WithTimeout(opt.HandshakeTimeout))
	}
	conn, err := acp.Start(ctx, exe, args, opts...)
	if err != nil {
		return nil, err
	}
	lifetime, stop := context.WithCancel(context.Background())
	return &Client{Transport: conn, queues: make(map[string]*sessionQueue), maxQueued: opt.MaxQueuedPrompts, lifetime: lifetime, stop: stop}, nil
}

// ErrQueueFull means the active turn already has the configured number of waiters.
var ErrQueueFull = errors.New("session prompt queue is full")

type sessionQueue struct {
	waiting []*Turn
}

// Turn represents a queued or running prompt. Multiple callers can await it.
type Turn struct {
	done           chan struct{}
	ctx            context.Context
	text           string
	stopWithdrawal func() bool
	stopOnClose    func() bool
	cancel         context.CancelFunc
	result         *PromptResult
	err            error
}

// Wait waits for completion. Its context limits only this wait.
func (t *Turn) Wait(ctx context.Context) (*PromptResult, error) {
	select {
	case <-t.done:
		return t.result, t.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Cancel withdraws this prompt, also requesting remote cancellation if it is running.
func (t *Turn) Cancel() { t.cancel() }

// Enqueue schedules a prompt in submission order within its session.
// Prompts for different sessions can run concurrently.
func (c *Client) Enqueue(ctx context.Context, sessionID, text string) (*Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sessionID == "" {
		return nil, fmt.Errorf("a session ID is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, acp.ErrClientClosed
	}
	if c.releasing[sessionID] {
		return nil, fmt.Errorf("session %q is being released", sessionID)
	}
	q := c.queues[sessionID]
	maxQueued := c.maxQueued
	if maxQueued == 0 {
		maxQueued = 64
	}
	if q != nil && len(q.waiting) >= maxQueued {
		return nil, ErrQueueFull
	}
	ctx, cancel := context.WithCancel(ctx)
	t := &Turn{ctx: ctx, text: text, done: make(chan struct{}), cancel: cancel}
	t.stopOnClose = context.AfterFunc(c.lifetime, cancel)
	if q == nil {
		q = &sessionQueue{}
		c.queues[sessionID] = q
		go c.runQueue(sessionID, q, t)
	} else {
		q.waiting = append(q.waiting, t)
		t.stopWithdrawal = context.AfterFunc(ctx, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if i := slices.Index(q.waiting, t); i >= 0 {
				q.waiting = slices.Delete(q.waiting, i, i+1)
				t.stopOnClose()
				t.err = ctx.Err()
				close(t.done)
			}
		})
	}
	return t, nil
}

func (c *Client) runQueue(id string, q *sessionQueue, t *Turn) {
	for {
		if t.err = t.ctx.Err(); t.err == nil {
			t.result, t.err = c.Prompt(t.ctx, id, t.text)
		}
		t.stopOnClose()
		t.cancel()
		c.mu.Lock()
		close(t.done)
		if len(q.waiting) == 0 {
			delete(c.queues, id)
			c.mu.Unlock()
			return
		}
		t = q.waiting[0]
		q.waiting = slices.Delete(q.waiting, 0, 1)
		t.stopWithdrawal()
		c.mu.Unlock()
	}
}

// ReleaseSession gives up a loaded session after any scheduled work has finished.
func (c *Client) ReleaseSession(ctx context.Context, id string) error {
	c.mu.Lock()
	if c.queues[id] != nil || c.releasing[id] {
		c.mu.Unlock()
		return fmt.Errorf("session %q still has queued work or is being released", id)
	}
	if c.releasing == nil {
		c.releasing = make(map[string]bool)
	}
	c.releasing[id] = true
	c.stopFollowers(id)
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.releasing, id)
		c.mu.Unlock()
	}()
	return c.Transport.ReleaseSession(ctx, id)
}

// Close cancels queued work and releases the child process.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	for id := range c.followers {
		c.stopFollowers(id)
	}
	c.stop()
	c.mu.Unlock()
	return c.Transport.Close()
}
