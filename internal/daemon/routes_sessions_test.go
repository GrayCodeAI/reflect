package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/testutil"
	contracts "github.com/GrayCodeAI/relay-go/tools"
)

// saveTestSession isolates session storage to a temp dir and persists a
// session with the given messages, returning its ID.
func saveTestSession(t *testing.T, id string, messages []session.Message) {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())

	sess := &session.Session{
		ID:       id,
		Model:    "test-model",
		Provider: "test-provider",
		Name:     "test-session",
		Messages: messages,
	}
	if err := session.Save(sess); err != nil {
		t.Fatalf("session.Save: %v", err)
	}
}

func TestDaemon_GetSession_Found(t *testing.T) {
	saveTestSession(t, "sess-detail", []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello", ToolUse: []contracts.ToolCall{{ID: "t1", Name: "Read"}}},
	})

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	resp, err := http.Get("http://" + addr + "/v1/sessions/sess-detail")
	if err != nil {
		t.Fatalf("GET /v1/sessions/sess-detail failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var detail SessionDetailResponse
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if detail.ID != "sess-detail" {
		t.Errorf("ID = %q, want %q", detail.ID, "sess-detail")
	}
	if detail.MessageCount != 2 {
		t.Errorf("MessageCount = %d, want 2", detail.MessageCount)
	}
	if detail.ToolCalls != 1 {
		t.Errorf("ToolCalls = %d, want 1", detail.ToolCalls)
	}
	if detail.Model != "test-model" {
		t.Errorf("Model = %q, want %q", detail.Model, "test-model")
	}
}

func TestDaemon_GetMessages_Pagination(t *testing.T) {
	msgs := make([]session.Message, 0, 5)
	for i := 0; i < 5; i++ {
		msgs = append(msgs, session.Message{Role: "user", Content: "msg"})
	}
	saveTestSession(t, "sess-messages", msgs)

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	resp, err := http.Get("http://" + addr + "/v1/sessions/sess-messages/messages?offset=2&limit=2")
	if err != nil {
		t.Fatalf("GET messages failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var page PaginatedResponse
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.Total != 5 {
		t.Errorf("Total = %d, want 5", page.Total)
	}
	if page.Offset != 2 {
		t.Errorf("Offset = %d, want 2", page.Offset)
	}
	if page.Limit != 2 {
		t.Errorf("Limit = %d, want 2", page.Limit)
	}
	if !page.HasMore {
		t.Error("HasMore = false, want true (5 total, offset 2, limit 2 leaves 1 more)")
	}
	data, ok := page.Data.([]interface{})
	if !ok {
		t.Fatalf("Data is %T, want []interface{}", page.Data)
	}
	if len(data) != 2 {
		t.Errorf("len(Data) = %d, want 2", len(data))
	}
}

func TestDaemon_GetMessages_NoPaginationParams(t *testing.T) {
	saveTestSession(t, "sess-default-page", []session.Message{
		{Role: "user", Content: "hi"},
	})

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	resp, err := http.Get("http://" + addr + "/v1/sessions/sess-default-page/messages")
	if err != nil {
		t.Fatalf("GET messages failed: %v", err)
	}
	defer resp.Body.Close()

	var page PaginatedResponse
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.Offset != 0 {
		t.Errorf("default Offset = %d, want 0", page.Offset)
	}
	if page.Limit != 50 {
		t.Errorf("default Limit = %d, want 50", page.Limit)
	}
	if page.HasMore {
		t.Error("HasMore = true, want false (only 1 message)")
	}
}

func TestDaemon_GetMessages_MissingSession(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	resp, err := http.Get("http://" + addr + "/v1/sessions/does-not-exist/messages")
	if err != nil {
		t.Fatalf("GET messages failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404, got %d", resp.StatusCode)
	}
}

func TestDaemon_DeleteSession_Success(t *testing.T) {
	saveTestSession(t, "sess-to-delete", []session.Message{{Role: "user", Content: "hi"}})

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	req, _ := http.NewRequest(http.MethodDelete, "http://"+addr+"/v1/sessions/sess-to-delete", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", resp.StatusCode)
	}

	// Deleting again should now 404 — the file is gone.
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("second DELETE failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("second delete: expected 404, got %d", resp2.StatusCode)
	}
}

func TestDaemon_DeleteSession_InvalidID(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	// A single path segment with a disallowed character (not a slash, which
	// the router would treat as a segment boundary rather than passing
	// through to the id-charset validation in handleDeleteSession).
	req, _ := http.NewRequest(http.MethodDelete, "http://"+addr+"/v1/sessions/bad%24id", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for id with disallowed characters, got %d", resp.StatusCode)
	}
}

func TestDaemon_DeleteSession_NotFound(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	req, _ := http.NewRequest(http.MethodDelete, "http://"+addr+"/v1/sessions/never-existed", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404, got %d", resp.StatusCode)
	}
}

func TestDaemon_SessionLineageMetadata(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	child := &session.Session{
		ID:              "child-lineage-1",
		ParentSessionID: "parent-lineage-1",
		BranchSummary:   "Implement Char A [branch: feat/char-a]",
		Model:           "test-model",
		Provider:        "test-provider",
		Name:            "Implement Char A",
		Messages:        []session.Message{{Role: "user", Content: "build A"}},
	}
	if err := session.Save(child); err != nil {
		t.Fatalf("session.Save: %v", err)
	}

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	// Saved session list includes parent_session_id.
	listResp, err := http.Get("http://" + addr + "/v1/sessions?scope=saved")
	if err != nil {
		t.Fatalf("GET /v1/sessions?scope=saved failed: %v", err)
	}
	defer listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d, want 200", listResp.StatusCode)
	}
	var summaries []struct {
		ID              string `json:"id"`
		ParentSessionID string `json:"parent_session_id"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&summaries); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(summaries) != 1 || summaries[0].ID != "child-lineage-1" || summaries[0].ParentSessionID != "parent-lineage-1" {
		t.Fatalf("unexpected saved session summaries: %+v", summaries)
	}

	// Session detail includes parent_session_id and branch_summary.
	detResp, err := http.Get("http://" + addr + "/v1/sessions/child-lineage-1")
	if err != nil {
		t.Fatalf("GET detail failed: %v", err)
	}
	defer detResp.Body.Close()
	var detail SessionDetailResponse
	if err := json.NewDecoder(detResp.Body).Decode(&detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail.ParentSessionID != "parent-lineage-1" || detail.BranchSummary != "Implement Char A [branch: feat/char-a]" {
		t.Fatalf("unexpected detail lineage: %+v", detail)
	}

	// Children endpoint lists child-lineage-1 under parent-lineage-1.
	parent := &session.Session{
		ID:       "parent-lineage-1",
		Model:    "test-model",
		Provider: "test-provider",
		Name:     "Parent Session",
	}
	if err := session.Save(parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	childResp, err := http.Get("http://" + addr + "/v1/sessions/parent-lineage-1/children")
	if err != nil {
		t.Fatalf("GET children failed: %v", err)
	}
	defer childResp.Body.Close()
	if childResp.StatusCode != http.StatusOK {
		t.Fatalf("children status = %d, want 200", childResp.StatusCode)
	}
	var children []ChildSessionSummary
	if err := json.NewDecoder(childResp.Body).Decode(&children); err != nil {
		t.Fatalf("decode children: %v", err)
	}
	if len(children) != 1 || children[0].ID != "child-lineage-1" {
		t.Fatalf("unexpected children response: %+v", children)
	}
}

func runDaemonGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
}

func TestDaemon_ChildWorktreeDiffMergeDropAndMockups(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	repo := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	runDaemonGit(t, repo, "init", "-b", "main")
	runDaemonGit(t, repo, "config", "user.email", "test@example.com")
	runDaemonGit(t, repo, "config", "user.name", "Reflect Test")
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDaemonGit(t, repo, "add", "main.go")
	runDaemonGit(t, repo, "commit", "-m", "init")

	wtPath, branch, _, err := gitworktree.CreateWithBranch(context.Background(), repo, "feat/web-child")
	if err != nil {
		t.Fatalf("CreateWithBranch: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtPath, "feature.txt"), []byte("child work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDaemonGit(t, wtPath, "add", "feature.txt")
	runDaemonGit(t, wtPath, "commit", "-m", "add feature")

	parent := &session.Session{ID: "web-parent-1", Name: "Parent", CWD: repo, Model: "m", Provider: "p"}
	child := &session.Session{
		ID: "web-child-1", ParentSessionID: "web-parent-1", Name: "Child",
		BranchSummary: "Feature [branch: " + branch + "]", CWD: wtPath, Model: "m", Provider: "p",
	}
	for _, s := range []*session.Session{parent, child} {
		if err := session.Save(s); err != nil {
			t.Fatal(err)
		}
	}

	mockupsDir := filepath.Join(repo, ".reflect", "specs", "web-mockup-spec", "mockups")
	if err := os.MkdirAll(mockupsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mockupsDir, "index.html"), []byte("<h1>Hi</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mockup.DefaultManager().Stop("web-mockup-spec") })

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	srv.apiLimiter.mu.Lock()
	srv.apiLimiter.burst = 100
	srv.apiLimiter.mu.Unlock()
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	// 1. GET diff
	diffResp, err := http.Get("http://" + addr + "/v1/sessions/web-parent-1/children/web-child-1/diff")
	if err != nil {
		t.Fatal(err)
	}
	defer diffResp.Body.Close()
	if diffResp.StatusCode != http.StatusOK {
		t.Fatalf("diff status=%d, want 200", diffResp.StatusCode)
	}
	var diffBody ChildDiffResponse
	if err := json.NewDecoder(diffResp.Body).Decode(&diffBody); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diffBody.Diff, "feature.txt") {
		t.Fatalf("expected feature.txt in diff:\n%s", diffBody.Diff)
	}

	// 2. POST merge (squash)
	mergeResp, err := http.Post("http://"+addr+"/v1/sessions/web-parent-1/children/web-child-1/merge",
		"application/json", bytes.NewBufferString(`{"strategy":"squash"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer mergeResp.Body.Close()
	if mergeResp.StatusCode != http.StatusOK {
		t.Fatalf("merge status=%d, want 200", mergeResp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(repo, "feature.txt")); err != nil {
		t.Fatalf("expected merged feature.txt in main repo: %v", err)
	}

	// 3. DELETE drop?force=true
	delReq, _ := http.NewRequest(http.MethodDelete, "http://"+addr+"/v1/sessions/web-parent-1/children/web-child-1?force=true", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	defer delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete status=%d, want 200", delResp.StatusCode)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed, err=%v", err)
	}

	// 4. GET /v1/specs/mockups & POST /v1/specs/mockups/preview
	mListResp, err := http.Get("http://" + addr + "/v1/specs/mockups")
	if err != nil {
		t.Fatal(err)
	}
	defer mListResp.Body.Close()
	var mockupsList SpecMockupsResponse
	if err := json.NewDecoder(mListResp.Body).Decode(&mockupsList); err != nil {
		t.Fatal(err)
	}
	if len(mockupsList.Specs) != 1 || mockupsList.Specs[0].Slug != "web-mockup-spec" || mockupsList.Specs[0].Running {
		t.Fatalf("unexpected specs mockup inventory: %+v", mockupsList)
	}

	mOpenResp, err := http.Post("http://"+addr+"/v1/specs/mockups/preview", "application/json", bytes.NewBufferString(`{"slug":"web-mockup-spec"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer mOpenResp.Body.Close()
	if mOpenResp.StatusCode != http.StatusOK {
		t.Fatalf("mockup preview start status=%d, want 200", mOpenResp.StatusCode)
	}
	var preview mockup.PreviewInfo
	if err := json.NewDecoder(mOpenResp.Body).Decode(&preview); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(preview.URL, "http://127.0.0.1:") {
		t.Fatalf("expected isolated 127.0.0.1 URL, got %q", preview.URL)
	}
}
