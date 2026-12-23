package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// childEnv makes the test binary run the command line it is given, so that
// runs are separate processes with an exit code. It may also name one of
// childPrograms.
const childEnv = "REFLECT_TEST_RUN_AS_CLI"

var childPrograms = map[string]func() error{
	"panics": func() error {
		panicSaveFn = func() { fmt.Println("saved") }
		panic("on purpose")
	},
	"waits for a program": func() error {
		program := exec.Command("sleep", "60")
		if err := procgroup.Start(program); err != nil {
			return err
		}
		fmt.Println(program.Process.Pid)
		return program.Wait()
	},
}

// runAsCLI does what main does.
func runAsCLI() {
	run := childPrograms[os.Getenv(childEnv)]
	if run == nil {
		run = Execute
	}
	if err := RunWithPanicRecovery(run); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var exit *ExitCodeError
		if errors.As(err, &exit) {
			exit.Exit()
		}
		os.Exit(1)
	}
	os.Exit(0)
}

// scriptedProvider is an OpenAI-compatible server. The prompt picks the
// answer.
func scriptedProvider(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"fake-model","object":"model"}]}`))
			return
		}
		ask, last := "", ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				last = fmt.Sprint(m.Content)
				ask += last
			}
		}
		if strings.Contains(ask, "FAIL") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid key","type":"authentication_error"}}`))
			return
		}
		delta, finish := `{"content":"All done."}`, "stop"
		switch {
		case strings.Contains(ask, "LOOP"):
			finish = "tool_calls"
			delta = fmt.Sprintf(`{"tool_calls":[{"index":0,"id":"c%d","type":"function","function":{"name":"Read","arguments":"{\"file_path\":\"note.txt\"}"}}]}`, len(req.Messages))
		case strings.Contains(last, "SLEEP") && req.Messages[len(req.Messages)-1].Role != "tool":
			finish = "tool_calls"
			delta = `{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"echo $$ > pid; sleep 60; touch late\"}"}}]}`
		case strings.Contains(ask, "TOUCH") && req.Messages[len(req.Messages)-1].Role != "tool":
			finish = "tool_calls"
			delta = `{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"touch touched\"}"}}]}`
		case strings.Contains(ask, "CUT"):
			finish = "length"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(last, "SLOW") {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", delta)
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", delta, finish)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// cliProject makes a trusted project with a home of its own, where provider is
// the model. The function it returns runs the test binary as the CLI in there.
func cliProject(t *testing.T, provider string) func(ctx context.Context, args ...string) *exec.Cmd {
	t.Helper()
	home := t.TempDir()
	dirs := map[string]string{}
	for _, name := range []string{"config", "state", "cache", "project"} {
		dirs[name] = filepath.Join(home, name)
		if err := os.Mkdir(dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := fmt.Sprintf(`{"custom_providers":[{"name":"fake","base_url":"%s/v1","model":"fake-model","tools":true}]}`, provider)
	if err := os.WriteFile(filepath.Join(dirs["config"], "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirs["project"], "note.txt"), []byte("a note"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := func(ctx context.Context, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		cmd.Dir = dirs["project"]
		// Nothing is inherited: no real keys, no real settings.
		cmd.Env = []string{
			childEnv + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home,
			"REFLECT_CONFIG_DIR=" + dirs["config"], "REFLECT_STATE_DIR=" + dirs["state"], "REFLECT_CACHE_DIR=" + dirs["cache"],
			"RELAY_STATE_DIR=" + dirs["state"], "REFLECT_AUTO_REFRESH_CATALOG=0", "DBUS_SESSION_BUS_ADDRESS=disabled:",
			"TMPDIR=" + home,
		}
		return cmd
	}
	if out, err := command(t.Context(), "trust", "add", dirs["project"]).CombinedOutput(); err != nil {
		t.Fatalf("trust: %v\n%s", err, out)
	}
	return command
}

// A script that checks the exit code must not take a failed or unfinished run
// for a finished one.
func TestHeadlessExitCodeTellsWhetherTheTaskFinished(t *testing.T) {
	provider := scriptedProvider(t)
	for _, tc := range []struct {
		name, want string
		ok         bool
		args       []string
	}{
		{"exec", "All done.", true, []string{"exec", "say done"}},
		{"exec json", "All done.", true, []string{"exec", "--output-format", "json", "say done"}},
		{"exec, turn limit", "turn_limit", false, []string{"exec", "--output-format", "json", "--max-turns", "2", "LOOP please"}},
		{"exec, cut off", "max_tokens", false, []string{"exec", "--output-format", "json", "CUT please"}},
		{"exec, provider failure", "invalid key", false, []string{"exec", "--output-format", "json", "FAIL please"}},
		{"exec, time is up", "time budget", false, []string{"exec", "--output-format", "json", "--timeout", "8s", "SLOW please"}},
		{"exec, nobody to approve", "nobody can give it in this run", true, []string{"exec", "--auto", "manual", "TOUCH a file"}},
		{"print", "All done.", true, []string{"-p", "say done"}},
		{"print, nobody to approve", "nobody can give it in this run", true, []string{"-p", "TOUCH a file"}},
		{"print, turn limit", "turn limit", false, []string{"-p", "--output-format", "json", "--max-turns", "2", "LOOP please"}},
		{"print, provider failure", "invalid key", false, []string{"-p", "--output-format", "json", "FAIL please"}},
		{"print json, provider failure", `"is_error":true`, false, []string{"-p", "--output-format", "json", "FAIL please"}},
		{"print, time is up", "time budget exhausted", false, []string{"-p", "--timeout", "8s", "SLOW please"}},
		{"print json, time is up", `"is_error":true`, false, []string{"-p", "--output-format", "json", "--timeout", "8s", "SLOW please"}},
		{"repl, last line", "All done.", true, []string{"--repl"}},
		{"repl, cut off", `"is_error":true`, true, []string{"--repl", "--output-format", "json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			cmd := cliProject(t, provider)(ctx, tc.args...)
			if tc.args[0] == "--repl" {
				cmd.Stdin = strings.NewReader("CUT please")
			}
			output, err := cmd.CombinedOutput()
			out := string(output)
			if (err == nil) != tc.ok || !strings.Contains(out, tc.want) {
				t.Errorf("err = %v, want success = %v and %q in:\n%s", err, tc.ok, tc.want, out)
			}
			if saved, _ := filepath.Glob(filepath.Join(cmd.Dir, "..", "state", "sessions", "*.jsonl")); len(saved) != 1 {
				t.Errorf("the session cannot be continued, saved: %v", saved)
			}
		})
	}
}

func TestCollectPlanningRejectsAPartialPlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		last engine.StreamEvent
		ok   bool
	}{
		{"complete", engine.StreamEvent{Type: "done", StopReason: engine.StopEndTurn}, true},
		{"cut off", engine.StreamEvent{Type: "done", StopReason: engine.StopMaxTokens}, false},
		{"out of time", engine.StreamEvent{Type: "done", StopReason: engine.StopTimeout}, false},
		{"declined", engine.StreamEvent{Type: "done", StopReason: engine.StopRefusal}, false},
		{"its only turn", engine.StreamEvent{Type: "done", StopReason: engine.StopTurnLimit}, true},
		{"failed", engine.StreamEvent{Type: "error", Content: "no key"}, false},
	} {
		events := make(chan engine.StreamEvent, 2)
		events <- engine.StreamEvent{Type: "content", Content: "- one feature"}
		events <- tc.last
		close(events)
		text, err := collectPlanning(events)
		if (err == nil) != tc.ok || text != "- one feature" {
			t.Errorf("%s: %q, %v", tc.name, text, err)
		}
	}
}

func TestUsingCustomProvider(t *testing.T) {
	previousStore, previousFlag := gateway.DefaultStore(), settingsFlag
	t.Cleanup(func() {
		gateway.SetDefaultStore(previousStore)
		settingsFlag = previousFlag
	})
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	if err := store.Set(t.Context(), gateway.AccountForEnv("OPENAI_API_KEY"), "synthetic-openai-key-1234567890"); err != nil {
		t.Fatal(err)
	}
	for provider, want := range map[string]bool{"My-Box": true, "openai": false} {
		settingsFlag = fmt.Sprintf(`{"provider":%q,"model":"m","custom_providers":[{"name":"my-box","base_url":"http://127.0.0.1:1/v1","model":"m"}]}`, provider)
		if got := usingCustomProvider(); got != want {
			t.Errorf("provider %s: %v, want %v", provider, got, want)
		}
	}
}

// Prompts for a private provider must not reach a cloud one because the
// private one's key is missing.
func TestPrivateProviderIsNeverReplaced(t *testing.T) {
	previousStore := gateway.DefaultStore()
	t.Cleanup(func() { gateway.SetDefaultStore(previousStore) })
	for _, tc := range []struct {
		name, chosen string
		boxKey       bool
		refused      bool
	}{
		{"private, no key", "my-box", false, true},
		{"private, usable", "my-box", true, false},
		{"local, no address", "ollama", false, true},
		{"cloud, no key", "anthropic", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			store := &gateway.MapStore{}
			gateway.SetDefaultStore(store)
			keys := []string{"OPENAI_API_KEY"}
			if tc.boxKey {
				keys = append(keys, "MY_BOX_KEY")
			}
			for _, name := range keys {
				if err := store.Set(t.Context(), gateway.AccountForEnv(name), "synthetic-key-1234567890-abcdef"); err != nil {
					t.Fatal(err)
				}
			}
			if err := reflectconfig.SetActiveProvider(t.Context(), tc.chosen); err != nil {
				t.Fatal(err)
			}
			settings := reflectconfig.Settings{CustomProviders: []reflectconfig.CustomProviderConfig{
				{Name: "my-box", BaseURL: "http://127.0.0.1:1/v1", Model: "m", APIKeyEnv: "MY_BOX_KEY"},
			}}
			selection := resolveSelection(settings)
			t.Logf("chosen %s, effective %s", tc.chosen, selection.Provider)
			err := checkPrivateProvider(settings, selection)
			if (err != nil) != tc.refused {
				t.Fatalf("err = %v, want refused = %v", err, tc.refused)
			}
			_, sessionErr := newConfiguredReflectSession(settings, "", "", "test", tool.NewRegistry(), nil)
			if (sessionErr != nil) != tc.refused {
				t.Fatalf("session err = %v, want refused = %v", sessionErr, tc.refused)
			}
		})
	}
}
