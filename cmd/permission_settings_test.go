package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// The guide says that nothing overrides a never rule, so every new session has
// to start with the saved ones, and with the other saved permission settings.
func TestSavedPermissionSettingsApplyToNewSessions(t *testing.T) {
	isolateChatCommandSweepEnv(t)
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	m := newTestChatModel()
	for _, command := range []string{
		"/permission never Bash(git push *)", "/permission deny Bash(git tag:*)",
		"/permission profile auto_network=off", "/permission spec-tests on", "/permission save",
	} {
		m.handleCommand(command)
	}
	if last := m.messages[len(m.messages)-1]; last.role != "system" {
		t.Fatalf("save: %s", last.content)
	}
	saved := reflectconfig.LoadSettings()

	plan, err := profile.Resolve(append(engine.HarnessSlots(), toolPluginSlots()...), append(engine.HarnessAlternatives(), toolPluginAlternatives()...),
		[]profile.Layer{{Plugins: []profile.Binding{{ID: "model", Plugin: "model.offline"}}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, start := range map[string]func() (*engine.Session, error){
		"chat": func() (*engine.Session, error) {
			sess := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", "", tool.NewRegistry(), false)
			return sess, configureSessionStartup(sess, saved)
		},
		"mission worker": func() (*engine.Session, error) {
			return missionSessionFactory(saved, plan)(t.Context(), "offline", "diagnostic", "", []tool.Tool{tool.BashTool{}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			sess, err := start()
			if err != nil {
				t.Fatal(err)
			}
			perm := sess.PermSvc()
			perm.SetAutonomy(safety.AutonomyYOLO)
			for _, command := range []string{"git push origin main", "git tag v1"} {
				decision := perm.EvaluateTool(t.Context(), safety.ToolCallInfo{Name: "Bash", Args: map[string]any{"command": command}})
				if decision.Outcome != safety.DecisionDeny {
					t.Errorf("%s: %s (%s), want it denied", command, decision.Outcome, decision.Reason)
				}
			}
			if perm.AutonomyProfile().AutoNetwork {
				t.Error("auto_network=off was forgotten")
			}
			if !perm.PolicySnapshot().SpecAllowTests {
				t.Error("spec-tests on was forgotten")
			}
		})
	}
}

// The model asks for `touch touched` in every run.
func TestRestrictionsReachTheAgent(t *testing.T) {
	provider := scriptedProvider(t)
	for _, tc := range []struct {
		name, saved string
		args        []string
		runs        bool
	}{
		{"none", "", nil, true},
		{"saved never rule", `"never_allow":["Bash(touch *)"],`, nil, false},
		{"--settings never rule", "", []string{"--settings", `{"never_allow":["Bash(touch *)"]}`}, false},
		{"--settings sandbox", "", []string{"--settings", `{"sandbox":"no-such-sandbox"}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home, project := t.TempDir(), t.TempDir()
			settings := fmt.Sprintf(`{%s"custom_providers":[{"name":"fake","base_url":"%s/v1","model":"fake-model","tools":true}]}`, tc.saved, provider)
			if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"trust", "add", project}, append([]string{"-p", "TOUCH please", "--allowed-tools", "Bash"}, tc.args...)} {
				cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
				cmd.Dir = project
				// Nothing is inherited: no real keys, no real settings.
				cmd.Env = []string{
					childEnv + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home,
					"REFLECT_CONFIG_DIR=" + home, "REFLECT_STATE_DIR=" + filepath.Join(home, "state"), "REFLECT_CACHE_DIR=" + filepath.Join(home, "cache"),
					"RELAY_STATE_DIR=" + filepath.Join(home, "state"), "REFLECT_AUTO_REFRESH_CATALOG=0", "DBUS_SESSION_BUS_ADDRESS=disabled:",
				}
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v: %v\n%s", args, err, out)
				}
			}
			if _, err := os.Stat(filepath.Join(project, "touched")); (err == nil) != tc.runs {
				t.Fatalf("the command ran = %v, want %v", err == nil, tc.runs)
			}
		})
	}
}

// An issue from an outsider asks for the command `touch touched`.
func TestAnOutsidersIssueRunsNoCommand(t *testing.T) {
	provider := scriptedProvider(t)
	for _, tc := range []struct {
		name, author string
		args         []string
		runs         bool
	}{
		{"one run", "NONE", nil, false},
		{"several attempts", "NONE", []string{"--fanout", "2"}, false},
		{"several attempts for the owner", "OWNER", []string{"--fanout", "2"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			event := filepath.Join(t.TempDir(), "event.json")
			if err := os.WriteFile(event, []byte(fmt.Sprintf(`{"issue":{"title":"t","body":"TOUCH please","author_association":%q}}`, tc.author)), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := cliProject(t, provider)(t.Context(), append([]string{"exec", "--auto", "yolo", "look at the issue"}, tc.args...)...)
			cmd.Env = append(cmd.Env, "GITHUB_ACTIONS=true", "GITHUB_EVENT_NAME=issues", "GITHUB_EVENT_PATH="+event)
			for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "start"}} {
				runGitTestCmd(t, cmd.Dir, args...)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var touched []string
			err := filepath.WalkDir(filepath.Dir(cmd.Dir), func(path string, _ os.DirEntry, err error) error {
				if filepath.Base(path) == "touched" {
					touched = append(touched, path)
				}
				return err
			})
			if err != nil || (len(touched) != 0) != tc.runs {
				t.Errorf("the command made %v, %v; want that it runs: %v", touched, err, tc.runs)
			}
		})
	}
}
