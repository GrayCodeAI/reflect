package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// What the user approves has to run, and what nobody has seen must not.
func TestAnApprovedCommandRuns(t *testing.T) {
	const command = "echo $(echo inner) >> ran.txt"
	for name, tt := range map[string]struct {
		autonomy safety.AutonomyLevel
		prepare  func(*PermissionService)
		answer   bool
		asked    int
		ran      int
	}{
		"approved each time": {safety.AutonomySemi, nil, true, 2, 2},
		"approved for good": {safety.AutonomySemi, func(p *PermissionService) {
			p.RememberSessionExact("Bash", command, true)
		}, false, 0, 2},
		"rejected": {safety.AutonomySemi, nil, false, 2, 0},
		"allowed by a pattern, seen by nobody": {safety.AutonomySemi, func(p *PermissionService) {
			p.RememberSessionRule("Bash", true)
		}, true, 0, 0},
		"runs without questions": {safety.AutonomyYOLO, nil, true, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			s := NewSession("", "", "test", tool.NewRegistry(tool.BashTool{}))
			s.Tools().SetWorkingDir(root)
			s.PermSvc().SetAutonomy(tt.autonomy)
			if tt.prepare != nil {
				tt.prepare(s.PermSvc())
			}
			asked := 0
			s.PermSvc().SetPermissionFn(func(req safety.PermissionRequest) {
				asked++
				req.Response <- tt.answer
			})
			for range 2 {
				result := executeTestTool(t, s, "Bash", map[string]interface{}{"command": command})
				if result.isErr != (tt.ran == 0) {
					t.Errorf("result: %s", result.output)
				}
				if tt.asked == 0 && tt.ran == 0 && !strings.Contains(result.output, "nobody was asked") {
					t.Errorf("the model learns no reason: %s", result.output)
				}
			}
			written, err := os.ReadFile(filepath.Join(root, "ran.txt"))
			if err != nil && tt.ran > 0 {
				t.Fatal(err)
			}
			if got := strings.Count(string(written), "inner\n"); got != tt.ran || asked != tt.asked {
				t.Errorf("ran %d times after %d questions, want %d after %d", got, asked, tt.ran, tt.asked)
			}
		})
	}
}
