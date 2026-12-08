package engine

// AssumptionStatus tracks whether an assumption has been verified.
type AssumptionStatus int

const (
	AssumptionUnverified AssumptionStatus = iota
	AssumptionConfirmed
	AssumptionFailed
)

// Assumption is a single assumption the agent is making.
type Assumption struct {
	Text   string
	Status AssumptionStatus
	Proof  string // evidence for/against
}

// AssumptionTracker logs and verifies agent assumptions.
type AssumptionTracker struct {
	Assumptions []Assumption
}
