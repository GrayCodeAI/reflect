// Package workflow is the Stage-1 namespace for workflow + workspace +
// trajectory types in package engine. See ../../docs/plans/engine-refactor-plan.md.
package workflow

// Step is one node in a Workflow.
type Step = WorkflowStep

// Result is the outcome of running a Workflow.
type Result = WorkflowResult

// Engine executes Workflows against a model-call function.
type Engine = WorkflowEngine
