package spec

import (
	"strings"
	"testing"
)

const mergeMainSpec = `# Requirements

## Widgets

### Requirement: Widget
The system SHALL create widgets.

#### Scenario: Create succeeds
- **WHEN** the user requests a widget
- **THEN** the system creates it

### Requirement: Other
The system SHALL remain.
`

// TestApplyDelta_ModifiedReplacesScenarioBody guards against treating
// "#### Scenario:" as the end of a requirement block. Doing so left the old
// scenario text behind and inserted the new requirement in the middle of it.
func TestApplyDelta_ModifiedReplacesScenarioBody(t *testing.T) {
	delta, err := ParseDeltaSpec(`# Delta

## MODIFIED Requirements

### Requirement: Widget
The system SHALL create widgets faster.

#### Scenario: Create succeeds
- **WHEN** the user requests a fast widget
- **THEN** the system creates it quickly
`)
	if err != nil {
		t.Fatal(err)
	}

	merged, err := ApplyDelta(mergeMainSpec, delta)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(merged, "requests a widget") {
		t.Fatalf("old scenario body survived the merge:\n%s", merged)
	}
	if !strings.Contains(merged, "requests a fast widget") {
		t.Fatalf("new scenario body missing:\n%s", merged)
	}
	if !strings.Contains(merged, "### Requirement: Other") {
		t.Fatalf("following requirement was dropped:\n%s", merged)
	}
	if got := strings.Count(merged, "### Requirement: Widget"); got != 1 {
		t.Fatalf("widget requirement appears %d times:\n%s", got, merged)
	}
}

// TestApplyDelta_RemovedDropsScenarios verifies removal takes the scenario
// body with it instead of leaving orphaned "#### Scenario" sections behind.
func TestApplyDelta_RemovedDropsScenarios(t *testing.T) {
	delta, err := ParseDeltaSpec(`# Delta

## REMOVED Requirements

### Requirement: Widget
**Reason**: superseded
`)
	if err != nil {
		t.Fatal(err)
	}

	merged, err := ApplyDelta(mergeMainSpec, delta)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(merged, "### Requirement: Widget") {
		t.Fatalf("removed requirement still present:\n%s", merged)
	}
	if strings.Contains(merged, "Scenario: Create succeeds") {
		t.Fatalf("scenario from removed requirement survived:\n%s", merged)
	}
	if !strings.Contains(merged, "### Requirement: Other") {
		t.Fatalf("following requirement was dropped:\n%s", merged)
	}
}
