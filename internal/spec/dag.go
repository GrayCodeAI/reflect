package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/fsutil"
)

// ArtifactState represents the current status of an artifact in the workflow.
type ArtifactState int

const (
	ArtifactBlocked ArtifactState = iota // dependencies not met
	ArtifactReady                        // dependencies met, not yet created
	ArtifactDone                         // output file exists
)

// ArtifactStatus is the computed state of a single artifact.
type ArtifactStatus struct {
	ID          string        `json:"id"`
	State       ArtifactState `json:"state"`
	OutputPath  string        `json:"output_path,omitempty"`
	MissingDeps []string      `json:"missing_deps,omitempty"`
}

// Graph represents the artifact dependency DAG for a schema within a
// specific change directory.
type Graph struct {
	schema    *Schema
	changeDir string // root of the current spec directory (e.g. .reflect/specs/<slug>/)
	artifacts []Artifact
	// adjacency list: artifact ID -> IDs that depend on it
	dependents map[string][]string
	// in-degree count per artifact
	inDegree map[string]int
}

// NewGraph creates a new artifact DAG for the given schema and change directory.
func NewGraph(schema *Schema, changeDir string) *Graph {
	g := &Graph{
		schema:     schema,
		changeDir:  changeDir,
		artifacts:  schema.Artifacts,
		dependents: make(map[string][]string),
		inDegree:   make(map[string]int),
	}

	// Build adjacency and in-degree maps
	for _, a := range g.artifacts {
		if _, ok := g.dependents[a.ID]; !ok {
			g.dependents[a.ID] = nil
		}
		if _, ok := g.inDegree[a.ID]; !ok {
			g.inDegree[a.ID] = 0
		}
	}
	for _, a := range g.artifacts {
		for _, dep := range a.Requires {
			g.dependents[dep] = append(g.dependents[dep], a.ID)
			g.inDegree[a.ID]++
		}
	}

	return g
}

// TopologicalOrder returns artifact IDs in dependency order using Kahn's
// algorithm. Returns an error if a cycle is detected.
func (g *Graph) TopologicalOrder() ([]string, error) {
	inDegree := make(map[string]int)
	for k, v := range g.inDegree {
		inDegree[k] = v
	}

	var queue []string
	for _, id := range g.schema.IDs() {
		if inDegree[id] == 0 {
			queue = append(queue, id)
		}
	}

	var order []string
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		order = append(order, id)
		for _, dep := range g.dependents[id] {
			inDegree[dep]--
			if inDegree[dep] == 0 {
				queue = append(queue, dep)
			}
		}
	}

	if len(order) != len(g.artifacts) {
		return nil, fmt.Errorf("cycle detected in artifact dependency graph")
	}
	return order, nil
}

// Status returns the computed state of a single artifact.
func (g *Graph) Status(artifactID string) ArtifactStatus {
	a := g.schema.ArtifactByID(artifactID)
	if a == nil {
		return ArtifactStatus{ID: artifactID, State: ArtifactBlocked}
	}

	outputPath := g.resolveOutput(a.Generates)
	exists := fileExists(outputPath)

	if exists {
		return ArtifactStatus{
			ID:         artifactID,
			State:      ArtifactDone,
			OutputPath: outputPath,
		}
	}

	var missing []string
	for _, depID := range a.Requires {
		depStatus := g.Status(depID)
		if depStatus.State != ArtifactDone {
			missing = append(missing, depID)
		}
	}

	if len(missing) > 0 {
		return ArtifactStatus{
			ID:          artifactID,
			State:       ArtifactBlocked,
			MissingDeps: missing,
		}
	}

	return ArtifactStatus{
		ID:         artifactID,
		State:      ArtifactReady,
		OutputPath: outputPath,
	}
}

// NextActionable returns IDs of artifacts that are ready to be created
// (dependencies met, output doesn't exist yet).
func (g *Graph) NextActionable() []string {
	var ready []string
	for _, a := range g.artifacts {
		s := g.Status(a.ID)
		if s.State == ArtifactReady {
			ready = append(ready, a.ID)
		}
	}
	return ready
}

// Progress returns (completed, total) artifact counts.
func (g *Graph) Progress() (int, int) {
	done := 0
	for _, a := range g.artifacts {
		if g.Status(a.ID).State == ArtifactDone {
			done++
		}
	}
	return done, len(g.artifacts)
}

// resolveOutput converts a generates pattern to an absolute path within the change dir.
func (g *Graph) resolveOutput(pattern string) string {
	if g.changeDir == "" {
		return pattern
	}
	cleaned := filepath.Clean(pattern)
	cleaned = strings.TrimLeft(cleaned, string(os.PathSeparator))
	parts := []string{}
	for _, part := range strings.Split(cleaned, string(os.PathSeparator)) {
		if part == "" || part == "." || part == ".." {
			continue
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		parts = []string{"artifact"}
	}
	return filepath.Join(append([]string{g.changeDir}, parts...)...)
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	return fsutil.Exists(path)
}
