package cmd

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/daemon"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/spf13/pflag"
)

func TestWebReminderRoutesRespectCLIToolSelection(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	oldProfile, oldPatches, oldSelection, oldDenies, oldExplicit, mounted := harnessProfile, harnessPatches, toolsFlag, disallowedToolsFlag, toolsFlagSet, mountedHarness.Swap(nil)
	t.Cleanup(func() {
		harnessProfile = oldProfile
		harnessPatches = oldPatches
		toolsFlag = oldSelection
		disallowedToolsFlag = oldDenies
		toolsFlagSet = oldExplicit
		mountedHarness.Store(mounted)
	})
	harnessProfile = "default"
	harnessPatches = nil
	for _, name := range []string{"tools", "disallowed-tools"} {
		f := webCmd.Flags().Lookup(name)
		if f == nil || f != rootCmd.Flags().Lookup(name) {
			t.Fatalf("direct web and profile-selected web disagree on --%s", name)
		}
	}
	type ruleCase struct {
		name           string
		args           []string
		create, remove bool
	}
	toolsFlagSet = false
	disallowedToolsFlag = nil
	if err := config.SaveGlobal(config.Settings{DisallowedTools: []string{"remind(workspace*)"}}); err != nil {
		t.Fatal(err)
	}
	if rights := browserScheduleControls(); rights.Create || !rights.Remove {
		t.Fatalf("persisted deny was bypassed: %+v", rights)
	}
	if err := config.SaveGlobal(config.Settings{}); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []ruleCase{
		{"implicit default", nil, true, true},
		{"empty allow", []string{"--tools="}, false, false},
		{"unrelated only", []string{"--tools", "Read"}, false, false},
		{"create alias", []string{"--tools", "remind"}, true, false},
		{"delete alias", []string{"--tools", "sChEduLe-DeLeTe"}, false, true},
		{"whitespace and commas", []string{"--tools", "LS, schedule_create\tSchedule-Delete"}, true, true},
		{"repeated flags", []string{"--tools", "schedule-delete", "--tools", "SCHEDULE_CREATE"}, true, true},
		{"default with named deny", []string{"--tools", "DEFAULT", "--disallowed-tools", "schedule-delete"}, true, false},
		{"deny before allow", []string{"--disallowed-tools", "ReMiNd", "--tools", "ScheduleCreate,ScheduleDelete"}, false, true},
		{"repeated deny aliases", []string{"--disallowed-tools", "schedule_create", "--disallowed-tools", "SCHEDULE_DELETE"}, false, false},
		{"conditional create only", []string{"--tools", "remind(check report),schedule-delete"}, false, true},
		{"conditional delete denied", []string{"--disallowed-tools", "schedule-delete(prior item)"}, true, false},
		{"alternate permission notation", []string{"--disallowed-tools", "remind:project*"}, false, true},
		{"wildcard argument deny", []string{"--tools", "default", "--disallowed-tools", "schedule_create(*)"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := pflag.NewFlagSet("web", pflag.ContinueOnError)
			f.StringArrayVar(&toolsFlag, "tools", nil, "")
			f.StringArrayVar(&disallowedToolsFlag, "disallowed-tools", nil, "")
			if err := f.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			toolsFlagSet = f.Changed("tools")
			s := daemon.New(daemon.Config{APIKey: "private", BrowserPairingCode: "pair", BrowserSchedules: browserScheduleControls}, nil)
			defer s.Stop(context.Background())
			id := "filtered-" + strconv.Itoa(i)
			log := eventlog.New(nil)
			log.AppendScheduleCreate(eventlog.ScheduleCreateFact{ID: "seed", Prompt: "keep", DueAt: time.Now().Add(time.Hour)})
			wire, err := eventlog.MarshalWire(log.Snapshot())
			if err != nil {
				t.Fatal(err)
			}
			if err := session.Save(&session.Session{ID: id, Events: wire}); err != nil {
				t.Fatal(err)
			}
			const origin = "http://127.0.0.1:4312"
			request := func(method, path, body string, want int) []byte {
				t.Helper()
				r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer private")
				r.Header.Set("Origin", origin)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("%s %s -> %d, want %d: %s", method, path, w.Code, want, w.Body)
				}
				return w.Body.Bytes()
			}
			base := "/web/sessions/" + id
			var activity struct {
				Controls daemon.BrowserScheduleControls `json:"schedule_controls"`
			}
			if err := json.Unmarshal(request("GET", base+"/activity", "", 200), &activity); err != nil || activity.Controls.Create != tc.create || activity.Controls.Remove != tc.remove {
				t.Fatalf("advertised rights %+v (%v)", activity, err)
			}
			post, patch, drop := 403, 403, 403
			if tc.create {
				post = 201
				patch = 200
			}
			if tc.remove {
				drop = 204
			}
			body := `{"prompt":"direct manual route","due_at":"2031-01-01T02:00:00Z"}`
			request("POST", base+"/reminders", body, post)
			request("PATCH", base+"/reminders/seed", body, patch)
			request("DELETE", base+"/reminders/seed", "", drop)
			saved, err := session.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			expected := 1
			if tc.create {
				expected += 2
			}
			if tc.remove {
				expected++
			}
			if len(saved.Events) != expected {
				t.Fatalf("denied route changed the journal: %d events want %d", len(saved.Events), expected)
			}
		})
	}
}
