package forge

import (
	"context"
	"strings"
	"testing"
)

func TestParseRemoteURL_AndSessionTracker(t *testing.T) {
	gh, ok := ParseRemoteURL("git@github.com:GrayCodeAI/reflect.git")
	if !ok || gh.Forge != "github" || gh.Slug() != "GrayCodeAI/reflect" {
		t.Fatalf("unexpected GitHub parse: ok=%v repo=%+v", ok, gh)
	}
	gl, ok := ParseRemoteURL("https://gitlab.example.com/team/sub/service.git")
	if !ok || gl.Forge != "gitlab" || gl.Slug() != "team/sub/service" {
		t.Fatalf("unexpected GitLab parse: ok=%v repo=%+v", ok, gl)
	}

	runner := func(_ context.Context, _ string, bin string, args ...string) ([]byte, error) {
		if bin == "git" {
			return []byte("https://github.com/deepseek-ai/deepseek-harness.git\n"), nil
		}
		if bin == "gh" && len(args) > 1 && args[1] == "view" {
			return []byte(`{
				"number": 42,
				"title": "Add forge status",
				"url": "https://github.com/deepseek-ai/deepseek-harness/pull/42",
				"state": "OPEN",
				"isDraft": false,
				"baseRefName": "main",
				"headRefName": "feat/forge",
				"mergeable": "MERGEABLE",
				"reviewDecision": "APPROVED",
				"statusCheckRollup": [
					{"name": "ci/test", "status": "COMPLETED", "conclusion": "SUCCESS"}
				]
			}`), nil
		}
		return []byte("[]"), nil
	}

	tr := NewSessionTracker(runner)
	snap, err := tr.Bind(context.Background(), t.TempDir(), 42)
	if err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if snap.Ref.Number != 42 || snap.State != StateOpen || snap.ChecksRollup != ChecksSuccess || snap.ReviewDecision != ReviewApproved {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if !strings.Contains(snap.URL, "/pull/42") {
		t.Fatalf("unexpected URL: %q", snap.URL)
	}
	tr.Unbind()
	ref, _ := tr.Bound()
	if ref != nil {
		t.Fatal("expected Unbind to clear bound ref")
	}
}

// GitHub and gh count a cancelled check as failed: the pull request is not
// ready to merge.
func TestCancelledCheckIsNotSuccess(t *testing.T) {
	provider := &GitHubProvider{Run: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte(`{"number":7,"state":"OPEN","statusCheckRollup":[
			{"name":"build","status":"COMPLETED","conclusion":"SUCCESS"},
			{"name":"test","status":"COMPLETED","conclusion":"CANCELLED"}
		]}`), nil
	}}
	snap, err := provider.View(context.Background(), t.TempDir(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if snap.ChecksRollup != ChecksFailure {
		t.Fatalf("checks = %q although the test job was cancelled, want %q", snap.ChecksRollup, ChecksFailure)
	}
}
