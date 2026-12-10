package config

import "testing"

func TestClassifierAuto_MergeSettings(t *testing.T) {
	base := Settings{}
	override := Settings{
		ClassifierAuto:               true,
		ClassifierAutoAllowDangerous: []string{"Bash(git push --force*)"},
	}
	merged := MergeSettings(base, override)
	if !merged.ClassifierAuto {
		t.Fatal("classifier_auto=true must merge on")
	}
	if len(merged.ClassifierAutoAllowDangerous) != 1 {
		t.Fatalf("allow-dangerous = %v, want one entry", merged.ClassifierAutoAllowDangerous)
	}

	// A zero override cannot silently disable an enabled base (bool merge
	// semantics, same as other opt-in flags in this file).
	merged = MergeSettings(merged, Settings{})
	if !merged.ClassifierAuto {
		t.Fatal("zero override must preserve classifier_auto")
	}
}

func TestClassifierAuto_ProjectSettingsStripped(t *testing.T) {
	project := Settings{
		ClassifierAuto:               true,
		ClassifierAutoAllowDangerous: []string{"Bash(git push --force*)"},
	}
	safe := projectSafeSettings(project)
	if safe.ClassifierAuto || len(safe.ClassifierAutoAllowDangerous) != 0 {
		t.Fatalf("project settings must not enable classifier auto or dangerous allows: %+v", safe)
	}
}

func TestClassifierAuto_SettingValue(t *testing.T) {
	s := Settings{ClassifierAuto: true, ClassifierAutoAllowDangerous: []string{"Bash(git push --force*)"}}
	v, ok := SettingValue(s, "classifier_auto")
	if !ok || v != "true" {
		t.Fatalf("SettingValue(classifier_auto) = %q,%v want true,true", v, ok)
	}
	v, ok = SettingValue(Settings{}, "classifier_auto")
	if !ok || v != "false" {
		t.Fatalf("default SettingValue(classifier_auto) = %q,%v want false,true", v, ok)
	}
	v, ok = SettingValue(s, "classifier_auto_allow_dangerous")
	if !ok || v != "Bash(git push --force*)" {
		t.Fatalf("SettingValue(classifier_auto_allow_dangerous) = %q,%v", v, ok)
	}
	// Invalid bool values are rejected before any save.
	if err := SetGlobalSetting("classifier_auto", "maybe"); err == nil {
		t.Fatal("invalid classifier_auto value must error")
	}
}
