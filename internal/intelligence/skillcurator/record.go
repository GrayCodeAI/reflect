package skillcurator

import (
	"path/filepath"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// RecordSkillUsage is a best-effort integration point for the Skill tool:
// it records a skill invocation in the user-scoped curator so the
// auto-archive review has accurate usage data. It never errors — skill
// execution must not be interrupted by curator bookkeeping. A fresh Curator
// is built per call, so recording reloads state under a bounded advisory
// file lock (see RecordUse); if the lock cannot be taken within the bound,
// this one increment is skipped rather than stalling the tool call.
func RecordSkillUsage(name string) {
	if name == "" {
		return
	}
	dir := filepath.Join(storage.StateDir(), "skills")
	c, err := New(Config{SkillsDir: dir, StateFile: filepath.Join(dir, ".curator_state.json")})
	if err != nil {
		return
	}
	c.RecordUse(name)
}
