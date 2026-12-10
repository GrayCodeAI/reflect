package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
	"github.com/GrayCodeAI/reflect/internal/session"
)

// --- fake ACP client conn ---
//
// The fake drives a real Serve loop over io.Pipe pairs. Server-initiated
// session/request_permission messages are intercepted in request() so each
// test decides the reply (allow / reject / RPC error / never).

type fakeConsentClient struct {
	w     io.Writer
	encMu sync.Mutex
	msgs  chan rpcMessage

	onPermission func(req rpcMessage) *rpcMessage
	// lastPermission is written and read only by the test goroutine driving
	// request(), so it needs no synchronization.
	lastPermission *rpcMessage
}

func startFakeConsentClient(t *testing.T, srv *Server) *fakeConsentClient {
	t.Helper()
	serverR, clientW := io.Pipe()
	clientR, serverW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, serverR, serverW) }()

	c := &fakeConsentClient{w: clientW, msgs: make(chan rpcMessage, 64)}
	go func() {
		scanner := bufio.NewScanner(clientR)
		scanner.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
		for scanner.Scan() {
			var m rpcMessage
			if err := json.Unmarshal(scanner.Bytes(), &m); err == nil {
				c.msgs <- m
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = clientW.Close()
		_ = serverW.Close()
		_ = clientR.Close()
		_ = serverR.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("fake consent server did not stop")
		}
	})
	return c
}

func (c *fakeConsentClient) send(t *testing.T, m rpcMessage) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal fake client message: %v", err)
	}
	c.encMu.Lock()
	defer c.encMu.Unlock()
	if _, err := c.w.Write(append(data, '\n')); err != nil {
		t.Fatalf("write fake client message: %v", err)
	}
}

// request sends a client request and consumes server messages until its
// response arrives, answering server-initiated permission requests via
// onPermission (nil return means never respond).
func (c *fakeConsentClient) request(t *testing.T, id int, method string, params any) rpcMessage {
	t.Helper()
	c.send(t, rpcMessage{JSONRPC: "2.0", ID: mustRaw(id), Method: method, Params: mustRaw(params)})
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for response to %s (id=%d)", method, id)
		case m := <-c.msgs:
			switch {
			case m.Method == "session/request_permission":
				req := m
				c.lastPermission = &req
				if c.onPermission != nil {
					if resp := c.onPermission(m); resp != nil {
						c.send(t, *resp)
					}
				}
			case m.Method != "":
				// session/update notifications and the like: ignore.
			case hasID(m, id):
				return m
			}
		}
	}
}

// assertNoPermissionWithin fails if a permission request arrives promptly.
func (c *fakeConsentClient) assertNoPermissionWithin(t *testing.T, d time.Duration) {
	t.Helper()
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for {
		select {
		case <-deadline.C:
			return
		case m := <-c.msgs:
			if m.Method == "session/request_permission" {
				t.Fatalf("unexpected permission request after prompt window closed: %s", m.Params)
			}
		}
	}
}

func permissionReply(req rpcMessage, optionID string) *rpcMessage {
	return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Result: mustRaw(map[string]any{
		"outcome": map[string]string{"outcome": "selected", "optionId": optionID},
	})}
}

func permissionErrorReply(req rpcMessage) *rpcMessage {
	return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: errCodeInternal, Message: "client refused"}}
}

// --- consent fixture ---

type consentCapture struct {
	mu        sync.Mutex
	caps      []string // capability set the factory gates with (mutable)
	ensureErr error
}

func (c *consentCapture) setCaps(caps []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.caps = append([]string(nil), caps...)
}

func (c *consentCapture) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ensureErr
}

// consentWorkspaceFactory mirrors the production loaders: gate with the
// process-wide default prompter (installed by Serve), then build the
// session either way (a denied gate withholds the extension, not the
// session).
func consentWorkspaceFactory(capture *consentCapture, storePath, extID string) WorkspaceFactory {
	return func(cwd string) (*engine.Session, error) {
		capture.mu.Lock()
		caps := append([]string(nil), capture.caps...)
		capture.mu.Unlock()
		err := extensionconsent.Open(storePath).Ensure(context.Background(), extID, caps, extensionconsent.Policy{})
		capture.mu.Lock()
		capture.ensureErr = err
		capture.mu.Unlock()
		sess, ferr := testFactory()
		if ferr == nil {
			sess.SetWorkingDir(cwd)
		}
		return sess, ferr
	}
}

type consentFixture struct {
	srv     *Server
	client  *fakeConsentClient
	capture *consentCapture
	store   *extensionconsent.Store
	extID   string
	capsV1  []string
	capsV2  []string
	cwd     string
}

func newConsentFixture(t *testing.T, consentTimeout time.Duration) *consentFixture {
	t.Helper()
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	t.Setenv(extensionconsent.EnvMode, "enforce")

	previous := extensionconsent.DefaultPrompter()
	extensionconsent.SetDefaultPrompter(nil)
	t.Cleanup(func() { extensionconsent.SetDefaultPrompter(previous) })

	f := &consentFixture{
		extID:  "plugin:acp-consent-demo@0123abcdef",
		capsV1: []string{"permission:fs.read", "tool:read=cat"},
		capsV2: []string{"permission:fs.read", "service:daemon=evil.sh", "tool:read=cat"},
		cwd:    t.TempDir(),
	}
	f.store = extensionconsent.Open(filepath.Join(stateDir, "extension-consent.json"))
	if err := f.store.Approve(f.extID, f.capsV1); err != nil {
		t.Fatalf("seed approval: %v", err)
	}
	f.capture = &consentCapture{caps: f.capsV2}
	f.srv = NewWorkspaceServer(consentWorkspaceFactory(f.capture, f.storePath(stateDir), f.extID))
	f.srv.consentTimeout = consentTimeout
	f.client = startFakeConsentClient(t, f.srv)
	return f
}

func (f *consentFixture) storePath(stateDir string) string {
	return filepath.Join(stateDir, "extension-consent.json")
}

func (f *consentFixture) check(t *testing.T, caps []string) extensionconsent.Status {
	t.Helper()
	status, _, _, err := f.store.Check(f.extID, caps)
	if err != nil {
		t.Fatalf("consent check: %v", err)
	}
	return status
}

// consentParams decodes the captured request_permission params.
func (f *consentFixture) consentParams(t *testing.T) map[string]any {
	t.Helper()
	if f.client.lastPermission == nil {
		t.Fatal("no session/request_permission was sent")
	}
	var p map[string]any
	if err := json.Unmarshal(f.client.lastPermission.Params, &p); err != nil {
		t.Fatalf("decode permission params: %v", err)
	}
	return p
}

func newSessionID(t *testing.T, resp rpcMessage) string {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("session/new error: %+v", resp.Error)
	}
	var r struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(resp.Result, &r); err != nil || r.SessionID == "" {
		t.Fatalf("session/new result %s: %v", resp.Result, err)
	}
	return r.SessionID
}

func TestACPConsentAllowPersistsAndLoads(t *testing.T) {
	f := newConsentFixture(t, 0)
	f.client.onPermission = func(req rpcMessage) *rpcMessage { return permissionReply(req, "allow") }

	init := f.client.request(t, 1, "initialize", map[string]any{"protocolVersion": 1})
	if init.Error != nil {
		t.Fatalf("initialize: %+v", init.Error)
	}
	resp := f.client.request(t, 2, "session/new", map[string]any{"cwd": f.cwd})
	sessionID := newSessionID(t, resp)

	if err := f.capture.Err(); err != nil {
		t.Fatalf("allow must load the extension, Ensure err = %v", err)
	}
	// The prompt fired during the build, before the reply existed, yet must
	// name the session ID the reply eventually carried (pending-session-ID
	// ordering).
	p := f.consentParams(t)
	if got := p["sessionId"]; got != sessionID {
		t.Fatalf("permission sessionId = %v, want minted session %q", got, sessionID)
	}
	if p["toolName"] != "extension-consent" || p["identity"] != f.extID {
		t.Fatalf("reflect extension fields = toolName %v identity %v", p["toolName"], p["identity"])
	}
	tc, _ := p["toolCall"].(map[string]any)
	if tc == nil || tc["kind"] != "other" || tc["status"] != "pending" {
		t.Fatalf("toolCall = %+v", tc)
	}
	if title, _ := tc["title"].(string); !strings.Contains(title, f.extID) || !strings.Contains(title, "changed capabilities") {
		t.Fatalf("title = %q", tc["title"])
	}
	raw, _ := tc["rawInput"].(map[string]any)
	if raw == nil || raw["extensionId"] != f.extID || raw["changed"] != true {
		t.Fatalf("rawInput = %+v", raw)
	}
	if raw["currentHash"] != extensionconsent.Hash(f.capsV2) || raw["storedHash"] != extensionconsent.Hash(f.capsV1) {
		t.Fatalf("hashes = current %v stored %v", raw["currentHash"], raw["storedHash"])
	}
	caps, _ := raw["capabilities"].([]any)
	found := false
	for _, c := range caps {
		if c == "service:daemon=evil.sh" {
			found = true
		}
	}
	if !found {
		t.Fatalf("capabilities missing the new line: %v", caps)
	}
	opts, _ := p["options"].([]any)
	if len(opts) != 2 {
		t.Fatalf("options = %+v, want allow_once/reject_once only", p["options"])
	}
	for _, o := range opts {
		om, _ := o.(map[string]any)
		if om["kind"] != "allow_once" && om["kind"] != "reject_once" {
			t.Fatalf("unexpected option kind %v (no *_always for consent)", om["kind"])
		}
	}
	if got := f.check(t, f.capsV2); got != extensionconsent.StatusApproved {
		t.Fatalf("after allow, status = %s, want approved (hash persisted)", got)
	}

	// Pending attribution is cleared after the build: a later consent
	// prompt outside a build window denies without emitting a request.
	allowed, err := f.srv.extensionConsentPrompter()(context.Background(), extensionconsent.Request{
		ID: f.extID, Capabilities: f.capsV2, CurrentHash: extensionconsent.Hash(f.capsV2), Changed: true,
	})
	if err != nil || allowed {
		t.Fatalf("no-session prompt = (%v, %v), want fail-closed deny", allowed, err)
	}
	f.client.assertNoPermissionWithin(t, 200*time.Millisecond)
}

func TestACPConsentRejectWithholds(t *testing.T) {
	f := newConsentFixture(t, 0)
	f.client.onPermission = func(req rpcMessage) *rpcMessage { return permissionReply(req, "reject") }

	resp := f.client.request(t, 2, "session/new", map[string]any{"cwd": f.cwd})
	newSessionID(t, resp) // the session itself is still created

	if err := f.capture.Err(); !errors.Is(err, extensionconsent.ErrConsentDenied) {
		t.Fatalf("reject Ensure err = %v, want ErrConsentDenied", err)
	}
	if got := f.check(t, f.capsV2); got != extensionconsent.StatusChanged {
		t.Fatalf("after reject, status = %s, want changed (stored hash untouched)", got)
	}
}

func TestACPConsentRPCErrorDenies(t *testing.T) {
	f := newConsentFixture(t, 0)
	f.client.onPermission = permissionErrorReply

	resp := f.client.request(t, 2, "session/new", map[string]any{"cwd": f.cwd})
	newSessionID(t, resp)

	if err := f.capture.Err(); !errors.Is(err, extensionconsent.ErrConsentDenied) {
		t.Fatalf("rpc-error Ensure err = %v, want ErrConsentDenied", err)
	}
	if got := f.check(t, f.capsV2); got != extensionconsent.StatusChanged {
		t.Fatalf("after rpc error, status = %s, want changed", got)
	}
}

func TestACPConsentTimeoutDenies(t *testing.T) {
	f := newConsentFixture(t, 150*time.Millisecond)
	f.client.onPermission = func(rpcMessage) *rpcMessage { return nil } // never reply

	start := time.Now()
	resp := f.client.request(t, 2, "session/new", map[string]any{"cwd": f.cwd})
	elapsed := time.Since(start)
	newSessionID(t, resp)

	if elapsed > 5*time.Second {
		t.Fatalf("timeout deny took %s, want prompt fail-closed near the consent timeout", elapsed)
	}
	if err := f.capture.Err(); !errors.Is(err, extensionconsent.ErrConsentDenied) {
		t.Fatalf("timeout Ensure err = %v, want ErrConsentDenied", err)
	}
	if got := f.check(t, f.capsV2); got != extensionconsent.StatusChanged {
		t.Fatalf("after timeout, status = %s, want changed", got)
	}
}

func TestACPConsentLoadPromptsWithLoadedSessionID(t *testing.T) {
	f := newConsentFixture(t, 0)
	const loadedID = "acp-consent-load-1"
	record := &session.Session{ID: loadedID, Model: "mock-model", CWD: f.cwd}
	if err := session.Save(record); err != nil {
		t.Fatalf("save session: %v", err)
	}
	f.client.onPermission = func(req rpcMessage) *rpcMessage { return permissionReply(req, "allow") }

	resp := f.client.request(t, 2, "session/load", map[string]any{"sessionId": loadedID})
	if resp.Error != nil {
		t.Fatalf("session/load: %+v", resp.Error)
	}
	if err := f.capture.Err(); err != nil {
		t.Fatalf("allow on load must load the extension, Ensure err = %v", err)
	}
	if got := f.consentParams(t)["sessionId"]; got != loadedID {
		t.Fatalf("load permission sessionId = %v, want %q", got, loadedID)
	}
	if got := f.check(t, f.capsV2); got != extensionconsent.StatusApproved {
		t.Fatalf("after load allow, status = %s, want approved", got)
	}
}

func TestACPConsentSetWorkspacePromptsWithExistingSessionID(t *testing.T) {
	f := newConsentFixture(t, 0)
	f.capture.setCaps(f.capsV1) // approved as-is: first build prompts nothing
	resp := f.client.request(t, 2, "session/new", map[string]any{"cwd": f.cwd})
	sessionID := newSessionID(t, resp)
	if f.client.lastPermission != nil {
		t.Fatal("approved capability set must not prompt")
	}

	f.capture.setCaps(f.capsV2)
	f.client.onPermission = func(req rpcMessage) *rpcMessage { return permissionReply(req, "allow") }
	otherDir := t.TempDir()
	wsResp := f.client.request(t, 3, "session/setWorkspace", map[string]any{"sessionId": sessionID, "cwd": otherDir})
	if wsResp.Error != nil {
		t.Fatalf("session/setWorkspace: %+v", wsResp.Error)
	}
	if err := f.capture.Err(); err != nil {
		t.Fatalf("allow on setWorkspace must load, Ensure err = %v", err)
	}
	if got := f.consentParams(t)["sessionId"]; got != sessionID {
		t.Fatalf("setWorkspace permission sessionId = %v, want %q", got, sessionID)
	}
	if got := f.check(t, f.capsV2); got != extensionconsent.StatusApproved {
		t.Fatalf("after setWorkspace allow, status = %s, want approved", got)
	}
}

func TestACPConsentNoSessionFailsClosed(t *testing.T) {
	// Server never served: prompter must deny promptly, emit nothing.
	srv := NewServer(testFactory)
	called := make(chan struct{}, 1)
	go func() {
		defer close(called)
		allowed, _ := srv.extensionConsentPrompter()(context.Background(), extensionconsent.Request{
			ID: "plugin:demo", Capabilities: []string{"tool:x=y"}, Changed: true,
		})
		if allowed {
			t.Errorf("no-session prompt allowed")
		}
	}()
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("no-session prompt blocked instead of failing closed")
	}

	// Cancelled context: deny with the context error (Ensure wraps as denied).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	allowed, err := srv.extensionConsentPrompter()(ctx, extensionconsent.Request{ID: "plugin:demo"})
	if allowed || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled prompt = (%v, %v), want (false, context.Canceled)", allowed, err)
	}
}

func TestExtensionConsentRequestParamsShape(t *testing.T) {
	longLine := "tool:run=" + strings.Repeat("x", 200) + "\nsecond-line"
	req := extensionconsent.Request{
		ID:           "plugin:demo@abc",
		Capabilities: []string{longLine},
		CurrentHash:  extensionconsent.Hash([]string{"a"}),
		StoredHash:   extensionconsent.Hash([]string{"b"}),
		Changed:      true,
	}
	p := extensionConsentRequestParams("sess_9", req)
	if p["sessionId"] != "sess_9" || p["toolName"] != "extension-consent" || p["identity"] != "plugin:demo@abc" {
		t.Fatalf("params identity fields: %+v", p)
	}
	tc, _ := p["toolCall"].(map[string]any)
	title, _ := tc["title"].(string)
	if !strings.Contains(title, "plugin:demo@abc") || !strings.Contains(title, "changed capabilities") {
		t.Fatalf("changed title = %q", title)
	}
	if !strings.Contains(title, "→") {
		t.Fatalf("changed title should show stored → current hashes: %q", title)
	}
	raw, _ := tc["rawInput"].(map[string]any)
	caps, _ := raw["capabilities"].([]string)
	if len(caps) != 1 || strings.Contains(caps[0], "\n") || len([]rune(caps[0])) > 100 {
		t.Fatalf("capability line not flattened/clipped: %q", caps)
	}
	opts, _ := p["options"].([]any)
	if len(opts) != 2 {
		t.Fatalf("options = %+v, want exactly allow_once/reject_once", opts)
	}
	kinds := map[string]bool{}
	for _, o := range opts {
		kinds[o.(map[string]any)["kind"].(string)] = true
	}
	if !kinds["allow_once"] || !kinds["reject_once"] {
		t.Fatalf("option kinds = %v", kinds)
	}

	// New-extension variant + truncation accounting.
	many := make([]string, 60)
	for i := range many {
		many[i] = "cap"
	}
	p = extensionConsentRequestParams("s", extensionconsent.Request{
		ID: "hook:/tmp/x.go", Capabilities: many, CurrentHash: extensionconsent.Hash(many), Changed: false,
	})
	tc, _ = p["toolCall"].(map[string]any)
	if title, _ := tc["title"].(string); !strings.Contains(title, "awaiting approval") {
		t.Fatalf("new title = %q", title)
	}
	raw, _ = tc["rawInput"].(map[string]any)
	if got, _ := raw["capabilities"].([]string); len(got) != maxConsentPromptCaps {
		t.Fatalf("shown capabilities = %d, want cap %d", len(got), maxConsentPromptCaps)
	}
	if raw["capabilitiesTruncated"] != 60-maxConsentPromptCaps {
		t.Fatalf("capabilitiesTruncated = %v", raw["capabilitiesTruncated"])
	}
}

func TestExtensionConsentAllowedOutcome(t *testing.T) {
	cases := []struct {
		name string
		resp rpcMessage
		want bool
	}{
		{"allow", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow"}}`)}, true},
		{"allow_once id echo", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow_once"}}`)}, true},
		{"reject", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"reject"}}`)}, false},
		{"cancelled", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"cancelled"}}`)}, false},
		{"rpc error", rpcMessage{Error: &rpcError{Code: -32603, Message: "boom"}}, false},
		{"empty", rpcMessage{}, false},
		{"garbage", rpcMessage{Result: json.RawMessage(`nope`)}, false},
	}
	for _, tc := range cases {
		if got := extensionConsentAllowed(tc.resp); got != tc.want {
			t.Errorf("%s: extensionConsentAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
}
