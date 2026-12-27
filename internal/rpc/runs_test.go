package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

type frame struct {
	ID            json.RawMessage
	Type, Command string
	RunID         string `json:"run_id"`
	Success       bool
	Error         *rpcError
	Data          struct {
		RunID               string `json:"run_id"`
		Disposition, Status string
		Active              *struct{ Cancelling bool }
		Queued              []struct {
			RunID string `json:"run_id"`
		}
	}
}

type frameSink chan frame

func (w frameSink) Write(p []byte) (int, error) {
	var f frame
	if err := json.Unmarshal(p, &f); err != nil {
		return 0, err
	}
	w <- f
	return len(p), nil
}

func (w frameSink) next(t *testing.T) frame {
	t.Helper()
	select {
	case f := <-w:
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("RPC did not respond")
	}
	return frame{}
}

func TestControlsStayResponsiveDuringSetupAndQueueSaturation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := New(func(string) (*engine.Session, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil, errors.New("fixture setup failed")
	})
	in, write := io.Pipe()
	out := make(frameSink, 128)
	done := make(chan error, 1)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	defer write.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	go func() { done <- s.Serve(ctx, in, out) }()
	send := func(msg string) {
		t.Helper()
		if _, err := fmt.Fprintln(write, msg); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"id":"a","type":"prompt","message":"wait"}`)
	start := out.next(t)
	if !start.Success || start.Data.RunID == "" {
		t.Fatalf("bad start %+v", start)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("factory never started")
	}
	for i := 0; i <= maxQueued; i++ {
		send(fmt.Sprintf(`{"id":%d,"type":"prompt","message":"next"}`, i))
	}
	full := out.next(t)
	if full.Success || full.Error == nil || full.Error.Code != "queue_full" || string(full.ID) != fmt.Sprint(maxQueued) {
		t.Fatalf("bad overflow %+v", full)
	}
	send(fmt.Sprintf(`{"id":"c","type":"cancel","params":{"run_id":%q}}`, start.Data.RunID))
	if f := out.next(t); !f.Success || f.Data.Disposition != "cancelling" {
		t.Fatalf("bad cancel %+v", f)
	}
	send(`{"id":30,"type":"get_state"}`)
	state := out.next(t)
	if state.Data.Active == nil || !state.Data.Active.Cancelling || len(state.Data.Queued) != maxQueued {
		t.Fatalf("bad state %+v", state)
	}
	dropped := state.Data.Queued[1].RunID
	send(fmt.Sprintf(`{"id":"d","type":"cancel","params":{"run_id":%q}}`, dropped))
	if f := out.next(t); !f.Success || f.Data.Disposition != "cancelled" {
		t.Fatalf("bad withdrawal %+v", f)
	}
	if f := out.next(t); f.Success || f.Error == nil || f.Error.Code != "cancelled" || string(f.ID) != "1" {
		t.Fatalf("bad prompt response %+v", f)
	}
	write.Close()
	close(release)
	if f := out.next(t); f.Type != "agent_settled" || f.RunID != start.Data.RunID || f.Data.Status != "cancelled" {
		t.Fatalf("bad settlement %+v", f)
	}
	for i, q := range state.Data.Queued {
		if i == 1 {
			continue
		}
		begin, fail, end := out.next(t), out.next(t), out.next(t)
		if begin.Data.RunID != q.RunID || string(begin.ID) != fmt.Sprint(i) || fail.Type != "agent_error" || fail.RunID != q.RunID || end.Type != "agent_settled" || end.Data.Status != "failed" || end.RunID != q.RunID {
			t.Fatalf("out of order or incorrect setup failure: %+v %+v %+v", begin, fail, end)
		}
	}
	select {
	case err := <-done:
		if err != nil || len(out) != 0 || calls.Load() != maxQueued {
			t.Fatalf("unexpected drain: %v %d %d", err, len(out), calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish")
	}
}

type disconnected struct{}

func (disconnected) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestBrokenOutputPreventsDispatch(t *testing.T) {
	var calls atomic.Int32
	s := New(func(string) (*engine.Session, error) { calls.Add(1); return nil, errors.New("unexpected") })
	line := `{"type":"prompt","message":"do work"}` + "\n"
	err := s.Serve(t.Context(), strings.NewReader(line+line), disconnected{})
	if !errors.Is(err, io.ErrClosedPipe) || calls.Load() != 0 {
		t.Fatalf("error=%v calls=%d", err, calls.Load())
	}
}

func TestPromptOutcomeRequiresNormalEnd(t *testing.T) {
	for _, tc := range []struct {
		reason engine.StopReason
		failed bool
		want   string
	}{
		{engine.StopEndTurn, false, "completed"},
		{engine.StopEndTurn, true, "failed"},
		{engine.StopCancelled, false, "cancelled"},
		{engine.StopMaxTokens, false, "incomplete"},
		{engine.StopChecksFailed, false, "incomplete"},
		{engine.StopTimeout, false, "incomplete"},
		{"", false, "incomplete"},
	} {
		got := outcome{reason: tc.reason, failed: tc.failed}.settlement(t.Context())
		if got["status"] != tc.want {
			t.Errorf("reason %v got %v", tc.reason, got)
		}
	}
}
