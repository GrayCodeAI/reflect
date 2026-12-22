package safety

import (
	"context"
	"testing"
)

func TestSpecStageTestRunsCoverNoOtherCommand(t *testing.T) {
	tests := map[string]DecisionOutcome{
		"go test ./...":                      DecisionAllow,
		"go test ./... 2>&1 | tail -20":      DecisionAllow,
		"npm run test:unit":                  DecisionAllow,
		"go test ./...; rm -r src":           DecisionDeny,
		"npm test && git push":               DecisionDeny,
		"make test\nrm -r src":               DecisionDeny,
		"go test ./... | xargs rm":           DecisionDeny,
		"go test $(rm -r src)":               DecisionDeny,
		"go test ./... > internal/server.go": DecisionDeny,
	}
	for command, want := range tests {
		pe := NewPermissionEngine()
		pe.Stage = SpecStageProposal
		pe.SetSpecAllowTests(true)
		if d := pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": command}}); d.Outcome != want {
			t.Errorf("%q = %v, want %v", command, d.Outcome, want)
		}
	}
}
