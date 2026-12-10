package cmd

import (
	"fmt"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

func TestAutonomyTierNames(t *testing.T) {
	if got := autonomyTierName(safety.AutonomyManual); got != "Manual" {
		t.Fatalf("Manual = %q, want Manual", got)
	}
	if got := autonomyTierName(safety.AutonomySemiAuto); got != "Semi-auto" {
		t.Fatalf("Semi-auto = %q, want Semi-auto", got)
	}
	if got := autonomyTierName(safety.AutonomyYOLO); got != "YOLO" {
		t.Fatalf("YOLO = %q, want YOLO", got)
	}
	// Deprecated aliases resolve to the canonical collapsed names.
	if got := autonomyTierName(safety.AutonomyBasic); got != "Manual" {
		t.Fatalf("legacy Basic = %q, want Manual", got)
	}
	if got := autonomyTierName(safety.AutonomyFull); got != "Semi-auto" {
		t.Fatalf("legacy Full = %q, want Semi-auto", got)
	}
}

func TestNextAutonomyTier_CyclesExactlyThreeModes(t *testing.T) {
	if len(autonomyTiers) != 3 {
		t.Fatalf("Ctrl+L cycle has %d modes, want exactly 3", len(autonomyTiers))
	}
	if nextAutonomyTier(safety.AutonomyManual) != safety.AutonomySemiAuto {
		t.Fatal("expected Manual -> Semi-auto")
	}
	if nextAutonomyTier(safety.AutonomySemiAuto) != safety.AutonomyYOLO {
		t.Fatal("expected Semi-auto -> YOLO")
	}
	if nextAutonomyTier(safety.AutonomyYOLO) != safety.AutonomyManual {
		t.Fatal("expected YOLO -> Manual wrap")
	}
	// Legacy intermediate values cycle from their migrated mode.
	if nextAutonomyTier(safety.AutonomyBasic) != safety.AutonomySemiAuto {
		t.Fatal("legacy Basic should cycle as Manual -> Semi-auto")
	}
	if nextAutonomyTier(safety.AutonomyFull) != safety.AutonomyYOLO {
		t.Fatal("legacy Full should cycle as Semi-auto -> YOLO")
	}
	// The cycle list is the single canonical list shared with the picker.
	if fmt.Sprint(autonomyTiers) != fmt.Sprint(safety.AllAutonomyLevels()) {
		t.Fatalf("cycle %v != AllAutonomyLevels %v", autonomyTiers, safety.AllAutonomyLevels())
	}
	if fmt.Sprint(allAutonomyTiers) != fmt.Sprint(safety.AllAutonomyLevels()) {
		t.Fatalf("picker tiers %v != AllAutonomyLevels %v", allAutonomyTiers, safety.AllAutonomyLevels())
	}
}

func TestAutonomyFromSettings(t *testing.T) {
	if autonomyFromSettings(2) != safety.AutonomySemiAuto {
		t.Fatal("settings autonomy 2 should map to Semi-auto")
	}
	if autonomyFromSettings(0) != safety.AutonomyManual {
		t.Fatal("settings 0 should map to Manual (explicitness resolved by caller)")
	}
	// Legacy persisted values migrate onto the collapsed modes.
	if autonomyFromSettings(1) != safety.AutonomyManual {
		t.Fatal("legacy settings 1 (Basic) should map to Manual")
	}
	if autonomyFromSettings(3) != safety.AutonomySemiAuto {
		t.Fatal("legacy settings 3 (Full) should map to Semi-auto")
	}
	if autonomyFromSettings(4) != safety.AutonomyYOLO {
		t.Fatal("settings 4 should map to YOLO")
	}
}

func TestResolveAutonomyFromSettings_SingleDefault(t *testing.T) {
	// Unset installs get the one default from every entry point.
	if got := resolveAutonomyFromSettings(0, false); got != safety.DefaultAutonomyLevel {
		t.Fatalf("unset = %v, want single default %v", got, safety.DefaultAutonomyLevel)
	}
	if got := resolveAutonomyFromSettings(0, false); got != DefaultAutonomy {
		t.Fatalf("unset = %v, want cmd DefaultAutonomy %v", got, DefaultAutonomy)
	}
	// Explicit Manual (0) is a real choice, not unset.
	if got := resolveAutonomyFromSettings(0, true); got != safety.AutonomyManual {
		t.Fatalf("explicit Manual = %v, want Manual", got)
	}
	// Legacy persisted values migrate stricter-or-equal.
	if got := resolveAutonomyFromSettings(1, false); got != safety.AutonomyManual {
		t.Fatalf("legacy Basic = %v, want Manual", got)
	}
	if got := resolveAutonomyFromSettings(3, false); got != safety.AutonomySemiAuto {
		t.Fatalf("legacy Full = %v, want Semi-auto", got)
	}
}

func TestAutonomyTierColorsDistinct(t *testing.T) {
	seen := make(map[string]bool)
	for _, l := range safety.AllAutonomyLevels() {
		c := fmt.Sprint(autonomyTierColor(l))
		if seen[c] {
			t.Fatalf("duplicate color for tier %v", l)
		}
		seen[c] = true
	}
}
