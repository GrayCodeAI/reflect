package cmd

import (
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

func TestAutonomyFlagKnowsItsLevels(t *testing.T) {
	var level autonomyFlag
	if err := level.Set("yollo"); err == nil || level != "" {
		t.Errorf("a mistyped level is taken as %q, %v", level, err)
	}
	if err := level.Set("yolo"); err != nil || level.level() != safety.AutonomyYOLO {
		t.Errorf("yolo is %v, %v", level.level(), err)
	}
}
