package streaming

import "sync"

// QueueMode is the typed delivery contract for a queued user message
// (G09; concepts mirror Pi's steer/followUp/enqueue split):
//
//   - QueueSteer: splice into the running turn after the current tool
//     batch, before the next model step. This is what the agent loop does
//     with SteeringQueue between batches.
//   - QueueFollowUp: hold until the current run ends, then deliver as the
//     next user turn. A follow-up is never spliced mid-run.
//   - QueueEnqueue: a plain next-turn prompt with no mid-run delivery.
//
// The zero value ("") is legacy behaviour: on SteeringQueue it means steer
// (every pre-mode message was drained between batches), on PromptQueue it
// means enqueue. Persisted shapes stay backward-compatible because fields
// are omitempty and "" decodes to the legacy meaning at every seam.
type QueueMode string

const (
	// QueueSteer splices after the current tool batch, mid-run.
	QueueSteer QueueMode = "steer"
	// QueueFollowUp delivers after the current run, as the next turn.
	QueueFollowUp QueueMode = "follow_up"
	// QueueEnqueue is a plain queued next-turn prompt.
	QueueEnqueue QueueMode = "enqueue"
)

// Effective is the mode a zero-value message behaves as on the steering
// queue (legacy messages predate modes and were all steering).
func (m QueueMode) steeringMode() QueueMode {
	if m == "" {
		return QueueSteer
	}
	return m
}

// SteeringQueue allows external callers (TUI, daemon) to inject messages
// into the agent loop between tool execution batches. This enables users
// to guide the agent without interrupting ongoing work.
type SteeringQueue struct {
	mu       sync.Mutex
	messages []SteeringMessage
	notify   chan struct{} // signals that a message was enqueued
}

// SteeringMessage represents a user guidance message injected into the agent loop.
type SteeringMessage struct {
	Content  string // user guidance text
	Priority int    // 0 = normal, 1 = high (inject immediately)
	// Mode is the typed delivery contract (see QueueMode). "" behaves as steer.
	Mode QueueMode `json:"mode,omitempty"`
}

// SteerMessage builds a mid-run steering message.
func SteerMessage(content string) SteeringMessage {
	return SteeringMessage{Content: content, Mode: QueueSteer}
}

// FollowUpMessage builds a message to deliver after the current run ends.
func FollowUpMessage(content string) SteeringMessage {
	return SteeringMessage{Content: content, Mode: QueueFollowUp}
}

// NewSteeringQueue creates a new SteeringQueue with an initialized notify channel.
func NewSteeringQueue() *SteeringQueue {
	return &SteeringQueue{
		notify: make(chan struct{}, 1),
	}
}

// Enqueue adds a steering message. Thread-safe — called from TUI goroutine.
func (sq *SteeringQueue) Enqueue(msg SteeringMessage) {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	if msg.Priority == 1 {
		// High-priority messages go to the front of the queue.
		sq.messages = append([]SteeringMessage{msg}, sq.messages...)
	} else {
		sq.messages = append(sq.messages, msg)
	}

	// Non-blocking signal on the notify channel.
	select {
	case sq.notify <- struct{}{}:
	default:
	}
}

// EnqueueMode adds a message with an explicit delivery mode.
func (sq *SteeringQueue) EnqueueMode(mode QueueMode, content string) {
	sq.Enqueue(SteeringMessage{Content: content, Mode: mode})
}

// Drain returns all pending steering messages and clears the queue.
// Called from agent loop goroutine between tool batches.
func (sq *SteeringQueue) Drain() []SteeringMessage {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	if len(sq.messages) == 0 {
		return nil
	}

	msgs := sq.messages
	sq.messages = nil
	return msgs
}

// DrainMode removes and returns only the messages whose effective mode is
// mode, leaving the rest queued. A zero mode matches any message.
func (sq *SteeringQueue) DrainMode(mode QueueMode) []SteeringMessage {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	if mode == "" {
		msgs := sq.messages
		sq.messages = nil
		return msgs
	}
	var out, keep []SteeringMessage
	for _, m := range sq.messages {
		if m.Mode.steeringMode() == mode {
			out = append(out, m)
		} else {
			keep = append(keep, m)
		}
	}
	sq.messages = keep
	return out
}

// DrainSteer removes and returns only steering messages (including legacy
// zero-mode ones), leaving follow-ups queued for run end. The agent loop
// calls this between tool batches so a follow-up is never spliced mid-run.
func (sq *SteeringQueue) DrainSteer() []SteeringMessage {
	return sq.DrainMode(QueueSteer)
}

// DrainFollowUp removes and returns only follow-up messages queued for
// delivery after the current run ends.
func (sq *SteeringQueue) DrainFollowUp() []SteeringMessage {
	return sq.DrainMode(QueueFollowUp)
}

// HasPending returns true if there are queued messages.
func (sq *SteeringQueue) HasPending() bool {
	sq.mu.Lock()
	defer sq.mu.Unlock()
	return len(sq.messages) > 0
}

// HasSteering returns true if a steering (mid-run) message is pending.
func (sq *SteeringQueue) HasSteering() bool {
	sq.mu.Lock()
	defer sq.mu.Unlock()
	for _, m := range sq.messages {
		if m.Mode.steeringMode() == QueueSteer {
			return true
		}
	}
	return false
}

// Clear discards all pending messages.
func (sq *SteeringQueue) Clear() {
	sq.mu.Lock()
	defer sq.mu.Unlock()
	sq.messages = nil
}

// Notify returns the channel that is signaled when a message is enqueued.
// Consumers can select on this to wake up when steering input arrives.
func (sq *SteeringQueue) Notify() <-chan struct{} {
	return sq.notify
}
