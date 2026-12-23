package safety

import "testing"

func TestParseAutonomyLevel(t *testing.T) {
	tests := []struct {
		input    string
		expected AutonomyLevel
	}{
		// Canonical names and values.
		{"0", AutonomyManual},
		{"manual", AutonomyManual},
		{"2", AutonomySemiAuto},
		{"semi-auto", AutonomySemiAuto},
		{"semiauto", AutonomySemiAuto},
		{"4", AutonomyYOLO},
		{"yolo", AutonomyYOLO},
		{"auto", AutonomyYOLO},
		// Deprecated aliases migrate onto the collapsed modes.
		{"supervised", AutonomyManual},
		{"basic", AutonomyManual},
		{"1", AutonomyManual},
		{"always-ask", AutonomyManual},
		{"scout", AutonomyManual},
		{"semi", AutonomySemiAuto},
		{"accept-edits", AutonomySemiAuto},
		{"builder", AutonomySemiAuto},
		{"3", AutonomySemiAuto},
		{"full", AutonomySemiAuto},
		{"operator", AutonomySemiAuto},
		{"dont_ask", AutonomyYOLO},
		{"autonomous", AutonomyYOLO},
		// Unknown/empty fail closed at Manual.
		{"unknown", AutonomyManual},
		{"", AutonomyManual},
	}
	for _, tt := range tests {
		if got := ParseAutonomyLevel(tt.input); got != tt.expected {
			t.Errorf("ParseAutonomyLevel(%q) = %d, want %d", tt.input, got, tt.expected)
		}
		_, known := LookupAutonomyLevel(tt.input)
		if want := tt.input != "unknown" && tt.input != ""; known != want {
			t.Errorf("LookupAutonomyLevel(%q) knows the name: %v, want %v", tt.input, known, want)
		}
	}
}

func TestAutonomyLevelString(t *testing.T) {
	for level, want := range map[AutonomyLevel]string{
		AutonomyManual:   "manual",
		AutonomySemiAuto: "semi-auto",
		AutonomyYOLO:     "yolo",
		// Legacy intermediate values report their migrated mode.
		AutonomyLevel(1):  "manual",
		AutonomyLevel(3):  "semi-auto",
		AutonomyLevel(99): "manual",
	} {
		if got := level.String(); got != want {
			t.Errorf("AutonomyLevel(%d).String() = %q, want %q", level, got, want)
		}
	}
}

func TestNormalizeAutonomyLevel_MigratesLegacyTiersStricterOrEqual(t *testing.T) {
	cases := []struct {
		in   AutonomyLevel
		want AutonomyLevel
	}{
		{AutonomySupervised, AutonomyManual},
		{AutonomyBasic, AutonomyManual},
		{AutonomySemi, AutonomySemiAuto},
		{AutonomyFull, AutonomySemiAuto},
		{AutonomyYOLO, AutonomyYOLO},
		{AutonomyLevel(1), AutonomyManual},
		{AutonomyLevel(3), AutonomySemiAuto},
		{AutonomyLevel(-1), AutonomyManual},
		{AutonomyLevel(99), AutonomyManual},
	}
	for _, c := range cases {
		if got := NormalizeAutonomyLevel(c.in); got != c.want {
			t.Errorf("NormalizeAutonomyLevel(%d) = %d, want %d", c.in, got, c.want)
		}
	}
	// Deprecated aliases are exact aliases of the canonical modes.
	if AutonomyBasic != AutonomyManual || AutonomySupervised != AutonomyManual {
		t.Fatal("legacy Manual aliases must equal AutonomyManual")
	}
	if AutonomySemi != AutonomySemiAuto || AutonomyFull != AutonomySemiAuto {
		t.Fatal("legacy Semi-auto aliases must equal AutonomySemiAuto")
	}
	if got := AllAutonomyLevels(); len(got) != 3 || got[0] != AutonomyManual || got[1] != AutonomySemiAuto || got[2] != AutonomyYOLO {
		t.Fatalf("AllAutonomyLevels() = %v, want [Manual SemiAuto YOLO]", got)
	}
}
