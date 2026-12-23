package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/cost"
	"github.com/GrayCodeAI/reflect/internal/session"
)

func TestBlockedPeerCanCancelTransport(t *testing.T) {
	clientEnd, ignored := net.Pipe()
	defer func() { _ = ignored.Close() }()
	deadline := time.AfterFunc(3*time.Second, func() { _ = ignored.Close() })
	defer deadline.Stop()
	_, err := Connect(t.Context(), clientEnd, clientEnd, WithTimeout(25*time.Millisecond))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked handshake returned %v", err)
	}

	r, w := io.Pipe()
	defer func() { _ = w.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- NewServer(testFactory).Serve(ctx, r, io.Discard) }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled server returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve remained blocked reading stdin")
	}
}

func TestColdResumeAndWorkspaceRebindKeepSpendAndUseConfiguredModel(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	id := "saved-coding-session"
	old := &session.Session{ID: id, Model: "previous-model", CWD: t.TempDir(), Spend: session.Spend{SpentUSD: 2.5}, WorkMode: "review"}
	if err := session.Save(old); err != nil {
		t.Fatal(err)
	}
	s := NewWorkspaceServer(func(cwd string) (*engine.Session, error) {
		sess, err := testFactory()
		if err != nil {
			return nil, err
		}
		sess.SetWorkingDir(cwd)
		sess.LifecycleSvc().Limits().SetMaxBudgetUSD(2)
		return sess, nil
	})
	defer s.teardown()
	var out bytes.Buffer
	s.w = &out
	s.handleSessionLoad(rpcMessage{ID: mustRaw(1), Params: mustRaw(loadSessionParams{SessionID: id})})
	var reply rpcMessage
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.Error != nil {
		t.Fatalf("load: %s %v", out.String(), err)
	}
	var result LoadSessionResult
	if err := json.Unmarshal(reply.Result, &result); err != nil || result.Model != "mock-model" {
		t.Fatalf("active model: %+v %v", result, err)
	}
	as := s.lookupSession(id)
	limits := as.sess.LifecycleSvc().Limits()
	if as.sess.Spend().SpentUSD != 2.5 || as.sess.WorkMode() != engine.WorkMode("review") || limits.MaxBudgetUSD() != 2 {
		t.Fatalf("load: spend %v mode %v budget %v", as.sess.Spend().SpentUSD, as.sess.WorkMode(), limits.MaxBudgetUSD())
	}
	as.sess.CostValue().Restore(cost.Snapshot{TotalCostUSD: 3})
	limits.Child(1).RecordCost(.75)
	out.Reset()
	nextDir := t.TempDir()
	s.handleSetWorkspace(rpcMessage{ID: mustRaw(2), Params: mustRaw(workspaceParams{SessionID: id, CWD: nextDir})})
	next := s.lookupSession(id)
	if next == as || next.sess.Spend().SpentUSD != 3.75 || next.sess.WorkingDir() != nextDir || next.sess.WorkMode() != engine.WorkMode("review") {
		t.Fatalf("move: %s, spend %v", out.String(), next.sess.Spend().SpentUSD)
	}
	select {
	case <-as.retired:
	default:
		t.Fatal("old event watchers were not woken")
	}
	record, err := session.Load(id)
	if err != nil || record.SpentUSD != 3.75 || record.Model != result.Model || record.CWD != nextDir {
		t.Fatalf("saved metadata: %+v, %v", record, err)
	}
}

func TestColdLoadRejectsRemoteWorkspaceBeforeLocalSessionCreation(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	saved := &session.Session{
		ID: "remote-child", CWD: t.TempDir(),
		RemoteWorkspace: &session.WorkspaceIdentity{Host: "work", Root: "remote-root"},
	}
	if err := session.Save(saved); err != nil {
		t.Fatal(err)
	}
	s := NewWorkspaceServer(func(string) (*engine.Session, error) {
		t.Fatal("local session factory ran for a remote conversation")
		return nil, nil
	})
	var out bytes.Buffer
	s.w = &out
	s.handleSessionLoad(rpcMessage{ID: mustRaw(1), Params: mustRaw(loadSessionParams{SessionID: saved.ID})})
	var reply rpcMessage
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Error == nil || reply.Error.Code != errCodeInvalidParams || s.lookupSession(saved.ID) != nil {
		t.Fatalf("remote session load returned %s", &out)
	}
	lock, err := lockSession(saved.ID)
	if err != nil {
		t.Fatalf("rejected load retained the conversation lease: %v", err)
	}
	lock.Release()
}

func TestRPCWriteHonorsDeadlineAfterHandshake(t *testing.T) {
	clientEnd, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	timer := time.AfterFunc(3*time.Second, func() { _ = peer.Close() })
	defer timer.Stop()
	go func() {
		line, err := bufio.NewReader(peer).ReadBytes('\n')
		var init rpcMessage
		if err == nil && json.Unmarshal(line, &init) == nil {
			_ = json.NewEncoder(peer).Encode(rpcMessage{JSONRPC: "2.0", ID: init.ID, Result: mustRaw(map[string]int{"protocolVersion": ProtocolVersion})})
		}
	}()
	client, err := Connect(t.Context(), clientEnd, clientEnd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, err := client.NewSession(ctx, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled session write: %v", err)
	}
}

func TestCancellationWithdrawsPendingReversePermission(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	_, server, cleanup := setupClientServer(t, WithOnPermissionRequest(func(req PermissionRequest) (bool, error) {
		close(started)
		<-release
		return true, nil
	}))
	defer cleanup()
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := make(chan bool, 1)
	go func() { out <- server.requestPermission(ctx, map[string]any{"sessionId": "one", "toolName": "Read"}) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("permission request never reached the client")
	}
	cancel()
	select {
	case allowed := <-out:
		if allowed {
			t.Fatal("cancelled action received approval")
		}
	case <-time.After(time.Second):
		t.Fatal("server is waiting for a withdrawn permission")
	}
}
