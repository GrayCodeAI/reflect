package config

import "testing"

func TestShipAutoCommitSettingMergeAndValue(t *testing.T) {
	// Default off (nil).
	s := Settings{}
	if v, ok := SettingValue(s, "shipautocommit"); !ok || v != "false" {
		t.Fatalf("default = %q ok=%v, want false", v, ok)
	}
	on := true
	merged := MergeSettings(s, Settings{ShipAutoCommit: &on})
	if merged.ShipAutoCommit == nil || !*merged.ShipAutoCommit {
		t.Fatal("merge must carry ShipAutoCommit")
	}
	// A project-scoped (repo-supplied) setting must never enable auto-ship:
	// projectSafeSettings strips it.
	p := Settings{ShipAutoCommit: &on}
	if got := projectSafeSettings(p); got.ShipAutoCommit != nil {
		t.Fatal("project settings must not carry ShipAutoCommit")
	}
}
