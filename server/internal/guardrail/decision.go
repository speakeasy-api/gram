package guardrail

// CheckStatus records whether a rule matched, returned false or failed to run.
type CheckStatus string

const (
	CheckMatched   CheckStatus = "matched"
	CheckAbstained CheckStatus = "abstained"
	CheckFailed    CheckStatus = "failed"
)

// CheckResult records one check's evidence. OnMatch preserves the declared
// effect even when the check fails or the policy is in ModeObserve.
type CheckResult struct {
	CheckID  string
	LabelIDs []string // Observation IDs read by the rule, including before a failure.
	Status   CheckStatus
	OnMatch  Effect
	Message  string
	Failure  *Failure // Set only for CheckFailed.
}

// FailureCode identifies why an assessment could not complete.
type FailureCode string

const (
	FailureSelection FailureCode = "selection"
	// FailureGuardrailUnavailable means the selected revision and its check
	// effects could not be loaded. A resolver must not assume observe-only.
	FailureGuardrailUnavailable FailureCode = "guardrail_unavailable"
	FailureConfiguration        FailureCode = "configuration"
	FailureContext              FailureCode = "context"
	FailureLabeler              FailureCode = "labeler"
	FailureMissingLabel         FailureCode = "missing_label"
	FailureRule                 FailureCode = "rule"
	FailureTimeout              FailureCode = "timeout"
)

// Failure describes an operational problem without exposing raw provider errors.
type Failure struct {
	Code          FailureCode
	MissingLabels []string // Required label names for which no observation was available.
}

// GuardrailEvaluation records the evidence for one pinned guardrail.
// Label names and check IDs are local to this guardrail.
type GuardrailEvaluation struct {
	Guardrail    PolicyGuardrail
	Labels       Labels
	CheckResults []CheckResult
	Failure      *Failure // A load or labeling failure can coexist with usable evidence.
}

// PolicyDecision preserves the evaluations for one assigned policy revision.
// A failed guardrail retains its place alongside successful evaluations.
// The engine reads the policy's enforcement and failure modes to resolve the call.
type PolicyDecision struct {
	Policy      Policy
	Evaluations []GuardrailEvaluation
	Failure     *Failure // Affects the whole policy.
}

// DecisionOutcome summarises one policy before the engine resolves the call.
type DecisionOutcome string

const (
	DecisionNoMatch  DecisionOutcome = "no_match"
	DecisionObserved DecisionOutcome = "observed"
	DecisionClarify  DecisionOutcome = "clarify"
	DecisionDeny     DecisionOutcome = "deny"
	DecisionError    DecisionOutcome = "error"
)

// Outcome will summarise the policy's guardrail evaluations. The engine
// must also inspect individual failures when applying the policy's failure mode.
func (d PolicyDecision) Outcome() DecisionOutcome {
	// TODO: Resolve deny, clarify, error, observed and no match in that order.
	return DecisionError
}

// ResponseKind tells the hook how to handle the pending action.
type ResponseKind string

const (
	ResponseContinue    ResponseKind = "continue"
	ResponseClarify     ResponseKind = "clarify"
	ResponseBlock       ResponseKind = "block"
	ResponseUnavailable ResponseKind = "unavailable"
	ResponseCancelled   ResponseKind = "cancelled"
)

// Response tells the hook how to handle the action. When a check determines
// the response, its policy and guardrail identify which check ID applies.
// For clarification, Message tells the agent what to ask before retrying.
type Response struct {
	Kind      ResponseKind
	PolicyID  string
	Guardrail *PolicyGuardrail // Nil when no specific guardrail determined the response.
	CheckID   string
	Message   string
}

// ActionEvaluation combines all policy decisions and one hook response
// for a single attempt to perform an action.
type ActionEvaluation struct {
	AttemptID string
	Decisions []PolicyDecision
	Response  Response
	Failure   *Failure // Affects the whole attempt.
}
