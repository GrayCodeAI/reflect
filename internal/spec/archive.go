package spec

// ConvergenceGap classifies a gap between spec and implementation.
type ConvergenceGap struct {
	Description string `json:"description"`
	Category    string `json:"category"` // missing, partial, contradicts, unrequested
	Severity    string `json:"severity"` // critical, high, medium, low
	Source      string `json:"source"`   // which spec requirement or section
}

// ConvergenceReport is the output of a convergence assessment.
type ConvergenceReport struct {
	Converged bool             `json:"converged"`
	Gaps      []ConvergenceGap `json:"gaps,omitempty"`
	Summary   string           `json:"summary"`
}
