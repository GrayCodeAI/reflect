package config

import "testing"

func TestSkillDistillationEnabledDefaultOff(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	if (Settings{}).SkillDistillationEnabled() {
		t.Fatal("unset skill_distillation must default OFF")
	}
	if (Settings{SkillDistillation: BoolPtr(false)}).SkillDistillationEnabled() {
		t.Fatal("skill_distillation=false must be OFF")
	}
	if !(Settings{SkillDistillation: BoolPtr(true)}).SkillDistillationEnabled() {
		t.Fatal("skill_distillation=true must be ON")
	}
}

func TestSkillDistillationEnabledEnvOverride(t *testing.T) {
	on := Settings{SkillDistillation: BoolPtr(true)}
	off := Settings{SkillDistillation: BoolPtr(false)}

	t.Setenv("REFLECT_SKILL_DISTILLATION", "0")
	if on.SkillDistillationEnabled() {
		t.Fatal("REFLECT_SKILL_DISTILLATION=0 must override an enabled setting to OFF")
	}
	t.Setenv("REFLECT_SKILL_DISTILLATION", "yes")
	if !off.SkillDistillationEnabled() {
		t.Fatal("REFLECT_SKILL_DISTILLATION=yes must override a disabled setting to ON")
	}
	t.Setenv("REFLECT_SKILL_DISTILLATION", "bogus")
	if on.SkillDistillationEnabled() {
		t.Fatal("unrecognised REFLECT_SKILL_DISTILLATION value must fail closed (OFF)")
	}
}

func TestSkillDistillationMergeAndProjectSafeStrip(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	merged := MergeSettings(Settings{}, Settings{SkillDistillation: BoolPtr(true)})
	if !merged.SkillDistillationEnabled() {
		t.Fatal("MergeSettings must propagate skill_distillation=true")
	}
	// A cloned repo must not opt itself into paying an LLM call at every
	// complex session end and writing global skills.
	project := Settings{SkillDistillation: BoolPtr(true)}
	if safe := projectSafeSettings(project); safe.SkillDistillation != nil {
		t.Fatal("projectSafeSettings must strip skill_distillation")
	}
}

func TestSkillDistillationSettingValue(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	if v, ok := SettingValue(Settings{}, "skill_distillation"); !ok || v != "false" {
		t.Fatalf("SettingValue default = %q,%v, want false,true", v, ok)
	}
	if v, ok := SettingValue(Settings{SkillDistillation: BoolPtr(true)}, "skill_distillation"); !ok || v != "true" {
		t.Fatalf("SettingValue enabled = %q,%v, want true,true", v, ok)
	}
}
