package guardrail

import "context"

// RuleCompiler prepares boolean CEL expressions against a shared labels schema.
// It needs no guardrail configuration or observations.
type RuleCompiler interface {
	// Compile will check syntax, field types, boolean output and cost limits.
	// Each labels.<name> exposes value (string), confidence and score (double)
	// and rank (int). A particular name or optional field may be absent at
	// evaluation time. Reading missing evidence must not silently yield zero.
	Compile(ctx context.Context, expression string) (RuleEvaluator, error)
}
