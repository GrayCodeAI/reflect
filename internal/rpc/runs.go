package rpc

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/GrayCodeAI/reflect"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/google/uuid"
)

// Leave room for cancellation even when a client pipelines more prompts
// than can be buffered. Match the input frame limit for total queued bytes.
const (
	maxQueued      = 16
	maxQueuedBytes = 8 << 20
)

type promptRun struct {
	id           string
	request      json.RawMessage
	message, cwd string
	ctx          context.Context
	cancel       context.CancelFunc
}

func (r *promptRun) size() int {
	return len(r.request) + len(r.message) + len(r.cwd)
}

func (r *promptRun) summary() map[string]any {
	return map[string]any{"run_id": r.id, "prompt_id": r.request, "cancelling": r.ctx != nil && r.ctx.Err() != nil}
}

type outcome struct {
	sessionID string
	reason    engine.StopReason
	failed    bool
}

func (o outcome) settlement(ctx context.Context) map[string]any {
	status := "incomplete"
	switch {
	case ctx.Err() != nil || o.reason == engine.StopCancelled:
		status, o.reason = "cancelled", engine.StopCancelled
	case o.failed:
		status = "failed"
	case o.reason == engine.StopEndTurn:
		status = "completed"
	}
	data := map[string]any{"status": status, "session_id": o.sessionID}
	if o.reason != "" {
		data["stop_reason"] = o.reason
	}
	return data
}

func (s *Server) submit(ctx context.Context, request json.RawMessage, message, cwd string) {
	r := &promptRun{id: uuid.NewString(), request: request, message: message, cwd: cwd}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		if len(s.queued) >= maxQueued || s.queuedBytes+r.size() > maxQueuedBytes {
			s.writeLocked(record{ID: request, Type: "response", Command: "prompt", Success: boolPtr(false), Error: &rpcError{Code: "queue_full", Message: "prompt queue is full"}})
			return
		}
		s.queued = append(s.queued, r)
		s.queuedBytes += r.size()
		return
	}
	s.startLocked(ctx, r)
	s.worker.Add(1)
	go s.drain(ctx, r)
}

func (s *Server) startLocked(ctx context.Context, r *promptRun) {
	r.ctx, r.cancel = context.WithCancel(ctx)
	s.active = r
	s.writeLocked(record{ID: r.request, Type: "response", Command: "prompt", Success: boolPtr(true), Data: map[string]any{
		"disposition": "started", "cwd": r.cwd, "run_id": r.id,
	}})
}

// Settlement and promotion share the control lock. Once a cancellation is
// acknowledged, a successful terminal event cannot race past it.
func (s *Server) drain(ctx context.Context, r *promptRun) {
	defer s.worker.Done()
	for {
		result := s.runPrompt(r)
		s.mu.Lock()
		data := result.settlement(r.ctx)
		r.cancel()
		s.writeLocked(record{Type: "agent_settled", RunID: r.id, Data: data})
		if len(s.queued) == 0 || ctx.Err() != nil {
			s.active = nil
			s.queued = nil
			s.queuedBytes = 0
			s.mu.Unlock()
			return
		}
		r = s.removeLocked(0)
		s.startLocked(ctx, r)
		s.mu.Unlock()
	}
}

func (s *Server) removeLocked(i int) *promptRun {
	r := s.queued[i]
	s.queued = slices.Delete(s.queued, i, i+1)
	s.queuedBytes -= r.size()
	return r
}

func (s *Server) state(id json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var active map[string]any
	if s.active != nil {
		active = s.active.summary()
	}
	queue := make([]map[string]any, 0, len(s.queued))
	for _, r := range s.queued {
		queue = append(queue, r.summary())
	}
	s.writeLocked(record{ID: id, Type: "response", Command: "get_state", Success: boolPtr(true), Data: map[string]any{
		"server": "reflect", "version": reflect.Version, "active": active, "queued": queue,
	}})
}

func (s *Server) cancelRun(id, params json.RawMessage) {
	var p struct {
		RunID string `json:"run_id"`
	}
	response := record{ID: id, Type: "response", Command: "cancel", Success: boolPtr(false)}
	if err := json.Unmarshal(params, &p); err != nil || p.RunID == "" {
		response.Error = &rpcError{Code: "invalid_target", Message: "cancel requires params.run_id"}
		s.write(response)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ack := func(disposition string) {
		response.Success = boolPtr(true)
		response.Data = map[string]string{"run_id": p.RunID, "disposition": disposition}
		s.writeLocked(response)
	}
	if s.active != nil && s.active.id == p.RunID {
		s.active.cancel()
		ack("cancelling")
		return
	}
	for i, r := range s.queued {
		if r.id == p.RunID {
			s.removeLocked(i)
			ack("cancelled")
			s.writeLocked(record{ID: r.request, RunID: r.id, Type: "response", Command: "prompt", Success: boolPtr(false), Error: &rpcError{Code: "cancelled", Message: "prompt cancelled before it started"}})
			return
		}
	}
	response.Error = &rpcError{Code: "unknown_run", Message: "run is no longer active or queued"}
	s.writeLocked(response)
}
