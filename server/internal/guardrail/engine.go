package guardrail

import (
	"context"
	"fmt"
)

// Engine records session history and assesses pending actions against the
// policies assigned to a project. Hook enforcement remains inactive.
type Engine struct {
	windowStore       WindowStore
	policyProvider    PolicyProvider
	guardrailProvider GuardrailProvider
	capsuleProvider   CapsuleProvider
}

// NewEngine binds the dependencies shared by recording and evaluation.
func NewEngine(
	windowStore WindowStore,
	policyProvider PolicyProvider,
	guardrailProvider GuardrailProvider,
	capsuleProvider CapsuleProvider,
) *Engine {
	return &Engine{
		windowStore:       windowStore,
		policyProvider:    policyProvider,
		guardrailProvider: guardrailProvider,
		capsuleProvider:   capsuleProvider,
	}
}

// EmptyPolicyProvider keeps the scaffold inactive for every project.
type EmptyPolicyProvider struct{}

// List returns no assignments, so evaluation never reads session history.
func (EmptyPolicyProvider) List(context.Context, Scope) ([]Policy, error) {
	return nil, nil
}

// Process records history or assesses a pending message without appending it.
// Only assessments return an evaluation.
func (e *Engine) Process(ctx context.Context, event Event) (*ActionEvaluation, error) {
	switch event.Message.Kind {
	case MessageUser, MessageAssistant, MessageToolCall, MessageToolResult:
		if err := e.windowStore.Append(ctx, event); err != nil {
			return nil, fmt.Errorf("append guardrail message: %w", err)
		}
		return nil, nil
	case MessagePendingToolCall:
		evaluation := e.evaluate(ctx, event)
		return &evaluation, nil
	default:
		return nil, fmt.Errorf("unsupported guardrail message kind %q", event.Message.Kind)
	}
}

// evaluate reads one frozen window for all applicable policies.
func (e *Engine) evaluate(ctx context.Context, event Event) ActionEvaluation {
	evaluation := ActionEvaluation{
		AttemptID: event.AttemptID,
		Decisions: nil,
		Response:  continueResponse(),
		Failure:   nil,
	}
	policies, err := e.policyProvider.List(ctx, event.Session.Scope)
	if err != nil {
		evaluation.Failure = &Failure{Code: FailureSelection, MissingLabels: nil}
		return evaluation
	}

	// Read history lazily so an empty project or a definite mismatch costs
	// no window read. Even a failed read is shared by all applicable policies.
	var window Window
	var windowErr error
	var read bool
	for _, policy := range policies {
		criteria := policy.AppliesTo
		if len(criteria.Servers) > 0 && event.Message.ToolOrigin == ToolOriginNative {
			continue
		}

		decision := PolicyDecision{Policy: policy, Evaluations: nil, Failure: nil}
		if len(criteria.Roles) > 0 || len(criteria.Tools) > 0 || len(criteria.Servers) > 0 {
			// TODO: Match remaining restrictions. Missing MCP identity is
			// unresolved, unlike a known native tool outside a server policy.
			decision.Failure = &Failure{Code: FailureConfiguration, MissingLabels: nil}
		} else {
			if !read {
				window, windowErr = e.windowStore.Read(ctx, event.Session)
				read = true
			}
			if windowErr != nil {
				decision.Failure = &Failure{Code: FailureContext, MissingLabels: nil}
			}
		}
		decision = e.evaluatePolicy(ctx, event, window, decision)
		evaluation.Decisions = append(evaluation.Decisions, decision)
	}
	evaluation.Response = resolve(evaluation.Decisions)
	return evaluation
}

// evaluatePolicy retains check effects even when a shared input is unavailable.
func (e *Engine) evaluatePolicy(ctx context.Context, event Event, window Window, decision PolicyDecision) PolicyDecision {
	policy := decision.Policy
	scope := event.Session.Scope
	state := State{Window: window, Current: &event.Message, Capsules: nil}
	if decision.Failure == nil {
		for _, id := range policy.CapsuleIDs {
			capsule, err := e.capsuleProvider.Get(ctx, scope, id)
			if err != nil {
				decision.Failure = &Failure{Code: FailureConfiguration, MissingLabels: nil}
				break
			}
			state.Capsules = append(state.Capsules, capsule)
		}
	}

	// Reserve one result per selection, including guardrails that fail to load.
	decision.Evaluations = make([]GuardrailEvaluation, len(policy.Guardrails))
	guardrails := make([]Guardrail, len(policy.Guardrails))
	for i, selected := range policy.Guardrails {
		result := &decision.Evaluations[i]
		result.Guardrail = selected
		g, err := e.guardrailProvider.Get(ctx, scope, selected)
		if err != nil {
			result.Failure = &Failure{Code: FailureGuardrailUnavailable, MissingLabels: nil}
			continue
		}
		if decision.Failure != nil {
			// Only the metadata is usable. Do not run rules on incomplete state.
			for _, check := range g.Checks {
				result.CheckResults = append(result.CheckResults, CheckResult{
					CheckID: check.ID, LabelIDs: nil, OnMatch: check.Effect, Message: "",
					Status: CheckFailed, Failure: decision.Failure,
				})
			}
			continue
		}
		guardrails[i] = g
	}
	if decision.Failure != nil {
		return decision
	}

	for i, g := range guardrails {
		result := &decision.Evaluations[i]
		if result.Failure != nil {
			continue
		}
		result.Labels, result.Failure = collectLabels(ctx, g.Labelers, state, event.AttemptID)
		// Let each rule decide whether it needs any missing answers.
		for _, check := range g.Checks {
			result.CheckResults = append(result.CheckResults, evaluateCheck(ctx, check, result.Labels))
		}
	}
	return decision
}

// collectLabels keeps each guardrail's observations private. A failing labeler
// can still supply usable evidence for checks that do not need the missing data.
func collectLabels(ctx context.Context, labelers []Labeler, state State, attemptID string) (Labels, *Failure) {
	labels := make(Labels)
	seen := make(map[string]bool)
	var failure *Failure
	for _, labeler := range labelers {
		observations, err := labeler.Label(ctx, state)
		if err != nil && failure == nil {
			failure = &Failure{Code: FailureLabeler, MissingLabels: nil}
		}
		for name, label := range observations {
			// Never let declaration order decide which producer a rule trusts.
			// Keep the name in seen so a third producer cannot restore it.
			if seen[name] {
				delete(labels, name)
				failure = &Failure{Code: FailureConfiguration, MissingLabels: nil}
				continue
			}
			seen[name] = true
			label.Provenance.WindowID = state.Window.ID
			label.Provenance.AttemptID = attemptID
			labels[name] = label
		}
	}
	return labels, failure
}

func evaluateCheck(ctx context.Context, check Check, labels Labels) CheckResult {
	evaluation, err := check.Evaluator.Evaluate(ctx, labels)
	result := CheckResult{
		CheckID: check.ID, LabelIDs: evaluation.LabelIDs, OnMatch: check.Effect,
		Status: CheckAbstained, Message: "", Failure: nil,
	}
	switch {
	case err != nil:
		result.Status = CheckFailed
		result.Failure = &Failure{Code: FailureRule, MissingLabels: nil}
	case evaluation.Matched:
		result.Status = CheckMatched
		result.Message = check.Message
	}
	return result
}

// resolve keeps the hook response unchanged while enforcement is inactive.
func resolve(decisions []PolicyDecision) Response {
	// TODO: Retain ModeObserve decisions as evidence. For ModeEnforce,
	// apply OnFailure to failed blocking or clarifying checks and to unavailable
	// definitions with unknown effects. Failed observations alone never stop a call.
	return continueResponse()
}

func continueResponse() Response {
	return Response{Kind: ResponseContinue, PolicyID: "", Guardrail: nil, CheckID: "", Message: ""}
}
