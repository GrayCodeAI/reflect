package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// openAICatalog is a cached model catalog with one OpenAI model.
const openAICatalog = `{"schema_version": "model-catalog/v1",
	"generated_at": "2026-01-01T00:00:00Z", "stale_after": "2099-01-01T00:00:00Z",
	"providers": {"openai": {"id": "openai", "name": "OpenAI"}},
	"api_protocols": {"openai-chat-completions": {"id": "openai-chat-completions", "name": "Chat"}},
	"deployments": {"openai-direct": {"id": "openai-direct", "name": "OpenAI", "provider_id": "openai",
		"api_protocol_id": "openai-chat-completions", "adapter_constructor": "openai", "native_model_id_source": "catalog_known"}},
	"models": {"openai/gpt-4o": {"id": "openai/gpt-4o", "provider_id": "openai", "name": "GPT-4o"}},
	"offerings": [{"id": "openai-direct:gpt-4o", "canonical_model_id": "openai/gpt-4o",
		"deployment_id": "openai-direct", "native_model_id": "gpt-4o", "pricing": {"status": "unknown"}}]}`

// commitToReview sets up a repository and a user who chose the private
// provider my-box, with or without its key, and also has an OpenAI key. It
// returns the commit, whose first review failed, and which providers were asked.
func commitToReview(t *testing.T, boxKey bool) (sha string, asked func() map[string]bool) {
	t.Helper()
	storage.SetTestDirs(t, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	relayDir := t.TempDir()
	t.Setenv("RELAY_STATE_DIR", relayDir)
	catalog := filepath.Join(relayDir, "model_catalog.json")
	t.Setenv("RELAY_MODEL_CATALOG_PATH", catalog)
	if err := os.WriteFile(catalog, []byte(openAICatalog), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	names := map[string]bool{}
	serve := func(name string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			names[name] = names[name] || r.Method == http.MethodPost
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if body, err := io.ReadAll(r.Body); err != nil || strings.Contains(string(body), "refuse this one") {
				http.Error(w, `{"error": {"message": "refused"}}`, http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"[]"},"finish_reason":"stop"}]}`)
		}))
		t.Cleanup(server.Close)
		return server.URL + "/v1"
	}
	raw, err := json.Marshal(map[string]any{"custom_providers": []map[string]any{
		{"name": "my-box", "base_url": serve("my-box"), "model": "m", "api_key_env": "MY_BOX_KEY"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(storage.ConfigDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage.ConfigDir(), "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := gateway.DefaultStore()
	t.Cleanup(func() { gateway.SetDefaultStore(previous) })
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	secrets := map[string]string{
		"OPENAI_API_KEY":  "synthetic-key-1234567890-abcdef",
		"OPENAI_BASE_URL": serve("openai"),
	}
	if boxKey {
		secrets["MY_BOX_KEY"] = "synthetic-key-1234567890-abcdef"
	}
	for name, value := range secrets {
		t.Setenv(name, value)
		if err := store.Set(t.Context(), gateway.AccountForEnv(name), value); err != nil {
			t.Fatal(err)
		}
	}
	if err := reflectconfig.SetActiveProvider(t.Context(), "my-box"); err != nil {
		t.Fatal(err)
	}

	t.Chdir(t.TempDir())
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "start")
	if err := os.WriteFile("a.go", []byte("package private\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "change")
	sha = git("rev-parse", "HEAD")
	reviews := openReviews(t)
	id, err := reviews.Create(sha)
	if err != nil {
		t.Fatal(err)
	}
	if err := reviews.SetStatus(id, ReviewStatusFailed); err != nil {
		t.Fatal(err)
	}
	return sha, func() map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		return names
	}
}

func openReviews(t *testing.T) *ReviewStore {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenReviewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// The code under review must reach the chosen provider and no other one.
func TestReviewKeepsToTheChosenProvider(t *testing.T) {
	for _, tc := range []struct {
		name   string
		boxKey bool
	}{
		{"usable", true},
		{"no key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sha, asked := commitToReview(t, tc.boxKey)
			err := runReviewRun(nil, []string{sha})
			if (err == nil) != tc.boxKey || asked()["my-box"] != tc.boxKey || asked()["openai"] {
				t.Fatalf("err = %v, asked: %v; want only my-box asked, and only with its key", err, asked())
			}
		})
	}
}

// A commit without a review could not be reviewed at all, and a review whose
// calls to the model failed counted as passed.
func TestReviewRunSaysWhetherItReviewed(t *testing.T) {
	commitToReview(t, true)
	commit := func(text string) string {
		t.Helper()
		if err := os.WriteFile("b.go", []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "change"}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		out, err := exec.Command("git", "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	for text, want := range map[string]ReviewStatus{"package b\n": ReviewStatusPassed, "// refuse this one\n": ReviewStatusFailed} {
		sha := commit(text)
		err := runReviewRun(nil, []string{sha[:10]})
		if (err == nil) != (want == ReviewStatusPassed) {
			t.Errorf("reviewing %q: %v", text, err)
		}
		if r, err := openReviews(t).GetBySHA(sha); err != nil || r == nil || r.Status != want {
			t.Errorf("the review of %q is %+v (%v), want it %s", text, r, err, want)
		}
	}

	if err := runReviewRun(nil, []string{"no-such-commit"}); err == nil {
		t.Error("a commit that does not exist was reviewed")
	}
	if _, err := reviewConcerns("bugs, typo"); err == nil {
		t.Error("an unknown concern was accepted")
	}
	if got, err := reviewConcerns("bugs"); err != nil || len(got) != 1 {
		t.Errorf("one concern gives %v (%v)", got, err)
	}
}

// Both used to look empty, so they passed.
func TestReviewSeesTheFirstCommitAndMerges(t *testing.T) {
	t.Chdir(t.TempDir())
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(file string) {
		t.Helper()
		if err := os.WriteFile(file, []byte("text of "+file+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("commit", "-q", "-m", file)
	}
	git("init", "-q", "-b", "main")
	commit("first.txt")
	git("switch", "-q", "-c", "topic")
	commit("topic.txt")
	git("switch", "-q", "main")
	commit("main.txt")
	git("merge", "-q", "--no-edit", "topic")
	for rev, want := range map[string]string{"HEAD~2": "first.txt", "HEAD": "topic.txt"} {
		if diff, err := getCommitDiff(git("rev-parse", rev)); err != nil || strings.Count(diff, "diff --git") != 1 || !strings.Contains(diff, "+text of "+want) {
			t.Errorf("the change of %s is %q (%v), want only %s", rev, diff, err, want)
		}
	}
}
