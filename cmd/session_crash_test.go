package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty"
)

// A run that is killed has changed the project already. Whoever goes on with
// its session must see the steps, each call with its result.
func TestKilledRunKeepsItsTurn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		run, next []string
		terminal  bool
	}{
		{"exec", []string{"exec", "look around"}, []string{"exec", "--continue", "go on"}, false},
		{"print", []string{"-p", "look around"}, []string{"--continue", "-p", "go on"}, false},
		{"chat", []string{"look around"}, []string{"--continue", "-p", "go on"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			var killed atomic.Bool
			thirdCall, afterKill := make(chan struct{}, 9), make(chan []string, 9)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent, results := sentConversation(r)
				delta, finish := fmt.Sprintf(`{"tool_calls":[{"index":0,"id":"c%d","type":"function","function":{"name":"Read","arguments":"{\"file_path\":\"note.txt\"}"}}]}`, results), "tool_calls"
				switch {
				case sent == nil:
					_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"fake-model","object":"model"}]}`))
					return
				case killed.Load():
					afterKill <- sent
					delta, finish = `{"content":"All done."}`, "stop"
				case results == 2:
					thirdCall <- struct{}{}
					<-r.Context().Done()
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", delta, finish)
			}))
			t.Cleanup(provider.Close)
			command := cliProject(t, provider.URL)
			run := command(ctx, tc.run...)
			secret := "ghp_" + strings.Repeat("a1B2", 9)
			if err := os.WriteFile(filepath.Join(run.Dir, "note.txt"), []byte("token "+secret), 0o600); err != nil {
				t.Fatal(err)
			}
			var screen strings.Builder
			shown := make(chan struct{})
			if tc.terminal {
				run.Env = append(run.Env, "TERM=xterm-256color")
				tty, err := pty.StartWithSize(run, &pty.Winsize{Rows: 40, Cols: 120})
				if err != nil {
					t.Fatal(err)
				}
				defer tty.Close()
				go func() {
					defer close(shown)
					_, _ = io.Copy(&screen, tty)
				}()
			} else {
				close(shown)
				if err := run.Start(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-thirdCall:
			case <-time.After(time.Minute):
			}
			reached := !killed.Swap(true)
			if err := run.Process.Kill(); err != nil {
				t.Fatalf("the run ended by itself: %v", err)
			}
			_ = run.Wait()
			<-shown
			sessions := filepath.Join(filepath.Dir(run.Dir), "state", "sessions")
			files, err := os.ReadDir(sessions)
			if err != nil || !reached {
				t.Fatalf("nothing was kept: %v\n%s", err, screen.String())
			}
			for _, file := range files {
				if data, err := os.ReadFile(filepath.Join(sessions, file.Name())); err == nil && strings.Contains(string(data), secret) {
					t.Errorf("%s has the token that the tool read", file.Name())
				}
			}

			out, err := command(ctx, tc.next...).CombinedOutput()
			if err != nil {
				t.Fatalf("going on: %v\n%s", err, out)
			}
			want := []string{"user look around", "call c0", "result c0", "call c1", "result c1", "user go on"}
			if got := <-afterKill; !slices.Equal(got, want) {
				t.Errorf("the model was sent %q, want %q", got, want)
			}
			if left, _ := filepath.Glob(filepath.Join(sessions, "*.wal")); len(left) != 0 {
				t.Errorf("left after the save: %v", left)
			}
		})
	}
}

// sentConversation returns the conversation in a request to an OpenAI-compatible
// server and the number of tool results in it.
func sentConversation(r *http.Request) (sent []string, results int) {
	var req struct {
		Messages []struct {
			Role      string `json:"role"`
			Content   any    `json:"content"`
			ToolCalls []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		return nil, 0
	}
	sent = []string{}
	for _, m := range req.Messages {
		switch {
		case m.Role == "tool":
			results++
			sent = append(sent, "result "+m.ToolCallID)
		case len(m.ToolCalls) > 0:
			for _, call := range m.ToolCalls {
				sent = append(sent, "call "+call.ID)
			}
		case m.Role != "system" && m.Role != "developer":
			sent = append(sent, m.Role+" "+fmt.Sprint(m.Content))
		}
	}
	return sent, results
}
