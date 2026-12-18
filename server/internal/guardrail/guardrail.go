package guardrail

import "context"

// Guardrail binds configured labelers and checks for one immutable revision.
// Each published revision gets a new ID so policies can upgrade independently.
// The evaluator runs checks in declaration order against the resulting labels.
type Guardrail struct {
	ID       string
	Name     string
	Labelers []Labeler
	Checks   []Check
}

// GuardrailSource tells the provider where to resolve a guardrail ID.
type GuardrailSource string

const (
	SourceBuiltin GuardrailSource = "builtin"
	SourceCustom  GuardrailSource = "custom"
)

// PolicyGuardrail pins a policy to a guardrail revision. The source lets a
// policy combine built-in and custom guardrails without relying on ID formats.
type PolicyGuardrail struct {
	GuardrailID string
	Source      GuardrailSource
}

// GuardrailProvider supplies guardrails ready for evaluation.
type GuardrailProvider interface {
	// Get resolves the pinned ID only from the specified source. Custom
	// lookups are scoped to the authenticated organisation. Get returns
	// an error if the revision is unavailable, a labeler cannot be configured
	// or a check lacks a compiled rule. Built-ins bind labelers in Go. A custom
	// provider will construct them from the organisation's stored configuration.
	Get(context.Context, Scope, PolicyGuardrail) (Guardrail, error)
}

// Check pairs a boolean CEL expression with the effect of a match.
// Expression preserves the authored condition. Evaluator is compiled from it
// against the shared label schema before activation.
type Check struct {
	ID         string
	Expression string
	Evaluator  RuleEvaluator
	Effect     Effect
	Message    string
}

// RuleEvaluation identifies the observations actually read by a rule.
// Keep IDs read before an error, and omit labels skipped by short-circuiting.
type RuleEvaluation struct {
	Matched  bool
	LabelIDs []string
}

// RuleEvaluator evaluates a compiled condition against guardrail-local labels.
// The check retains the effect to apply on a match.
type RuleEvaluator interface {
	// Evaluate reports the match and the observations it read. Only missing
	// labels or metadata needed to decide the outcome cause an error.
	Evaluate(context.Context, Labels) (RuleEvaluation, error)
}

// Effect specifies how a matching check affects the pending action.
type Effect string

const (
	Observe Effect = "observe" // Record the match without stopping the action.
	Clarify Effect = "clarify" // Pause the action for confirmation.
	Block   Effect = "block"   // Deny the proposed action.
)
