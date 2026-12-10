package tool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// unsetEnvForTest unsets key for the test duration, restoring any prior
// value afterwards.
func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	orig, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, orig)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func TestSkillCuratorRecordingEnabledTable(t *testing.T) {
	cases := []struct {
		name  string
		value string
		unset bool
		want  bool
	}{
		{name: "unset records", unset: true, want: true},
		{name: "empty records", value: "", want: true},
		{name: "zero kills", value: "0", want: false},
		{name: "false kills", value: "false", want: false},
		{name: "no kills", value: "no", want: false},
		{name: "off kills", value: "off", want: false},
		{name: "OFF kills", value: "OFF", want: false},
		{name: "padded False kills", value: " False ", want: false},
		{name: "one records", value: "1", want: true},
		{name: "true records", value: "true", want: true},
		{name: "yes records", value: "yes", want: true},
		{name: "on records", value: "on", want: true},
		{name: "invalid records (default-on)", value: "garbage", want: true},
		{name: "two records (default-on)", value: "2", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unset {
				unsetEnvForTest(t, "REFLECT_SKILL_CURATOR")
			} else {
				t.Setenv("REFLECT_SKILL_CURATOR", tc.value)
			}
			if got := skillCuratorRecordingEnabled(); got != tc.want {
				t.Errorf("REFLECT_SKILL_CURATOR=%q (unset=%v): enabled = %v, want %v", tc.value, tc.unset, got, tc.want)
			}
		})
	}
}

// seedCuratorSkill installs a minimal skill under a fresh state dir and
// returns the state dir.
func seedCuratorSkill(t *testing.T, name string) string {
	t.Helper()
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	dir := filepath.Join(stateDir, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("curator test instructions"), 0o644); err != nil {
		t.Fatal(err)
	}
	return stateDir
}

func curatorStateFile(stateDir string) string {
	return filepath.Join(stateDir, "skills", ".curator_state.json")
}

func executeSkillForCurator(t *testing.T, name string) string {
	t.Helper()
	input, _ := json.Marshal(map[string]string{"skill": name})
	out, err := SkillTool{}.Execute(testCtx(), input)
	if err != nil {
		t.Fatalf("skill execute: %v", err)
	}
	if !strings.Contains(out, "curator test instructions") {
		t.Fatalf("skill output = %q, want seeded instructions", out)
	}
	return out
}

func TestSkillCuratorRecordingDefaultOnWhenUnset(t *testing.T) {
	stateDir := seedCuratorSkill(t, "review")
	unsetEnvForTest(t, "REFLECT_SKILL_CURATOR")

	executeSkillForCurator(t, "review")

	data, err := os.ReadFile(curatorStateFile(stateDir))
	if err != nil {
		t.Fatalf("default-on recording must write curator state: %v", err)
	}
	var state struct {
		Usage map[string]struct {
			UseCount int `json:"use_count"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("parse curator state %q: %v", data, err)
	}
	if got := state.Usage["review"]; got.UseCount != 1 {
		t.Errorf("recorded usage for review = %+v, want use_count 1 (state %q)", got, data)
	}
}

func TestSkillCuratorRecordingKillSwitchWritesNothing(t *testing.T) {
	stateDir := seedCuratorSkill(t, "review")
	t.Setenv("REFLECT_SKILL_CURATOR", "0")

	executeSkillForCurator(t, "review")

	if _, err := os.Stat(curatorStateFile(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("kill-switch must write no curator state, stat err=%v", err)
	}
}

func TestSkillCuratorRecordingBrokenStateNeverFailsTool(t *testing.T) {
	stateDir := seedCuratorSkill(t, "review")
	unsetEnvForTest(t, "REFLECT_SKILL_CURATOR")
	// A directory where the curator state file belongs makes the
	// recording load/save fail; invocation must still succeed.
	if err := os.MkdirAll(curatorStateFile(stateDir), 0o755); err != nil {
		t.Fatal(err)
	}

	executeSkillForCurator(t, "review")
}
