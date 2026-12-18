package guardrail

import "context"

// Policy groups one or more guardrails that share applicability criteria,
// capsule guidance, enforcement mode and failure handling.
type Policy struct {
	ID             string
	OrganizationID string
	Name           string
	Revision       int64

	// Each entry pins a guardrail revision by source and ID. The same
	// source and ID pair may appear only once per policy.
	Guardrails []PolicyGuardrail
	CapsuleIDs []string
	AppliesTo  ApplicabilityCriteria
	Mode       EnforcementMode
	OnFailure  FailureMode
}

// EnforcementMode controls how the engine uses this policy's decision.
// The evaluator preserves each check's declared effect in both modes.
type EnforcementMode string

const (
	// ModeObserve records matches and failures without affecting the hook response.
	ModeObserve EnforcementMode = "observe"
	// ModeEnforce applies check effects and the policy's failure mode.
	ModeEnforce EnforcementMode = "enforce"
)

// ApplicabilityCriteria determines whether a policy applies to an actor and
// proposed action within an assigned project. An empty field imposes no
// restriction. Each populated field must match at least one value.
type ApplicabilityCriteria struct {
	Roles   []string
	Tools   []string
	Servers []string
}

// FailureMode determines what happens in ModeEnforce when a check that
// could block or clarify an action cannot be evaluated.
// A failed observation alone never stops the action.
type FailureMode string

const (
	FailOpen   FailureMode = "open"   // Record the failure and honour any other matches.
	FailClosed FailureMode = "closed" // Return unavailable unless a block takes precedence.
)

// Capsule holds an immutable revision of an organisation's guidance.
// Each revision gets a new ID so existing policies retain their guidance.
// Labelers use the content as context. The rule compiler must never interpret it as CEL.
type Capsule struct {
	ID             string
	OrganizationID string
	Name           string
	Content        string
}

// CapsuleProvider loads a pinned capsule within the authenticated organisation.
// A missing or inaccessible capsule must surface as an error so the engine
// can record the affected policy's failure instead of silently omitting guidance.
type CapsuleProvider interface {
	Get(ctx context.Context, scope Scope, id string) (Capsule, error)
}

// Assignment connects a policy to a project in the same organisation.
// Each policy and project pair is unique and follows the active policy revision.
type Assignment struct {
	ID        string
	PolicyID  string
	ProjectID string
}

// PolicyProvider lists policies assigned to the authenticated project in
// both modes. The engine checks each policy's criteria against the actor's
// roles and the pending tool and server.
type PolicyProvider interface {
	// List returns an empty slice when no assignments exist. A lookup
	// failure returns an error because the applicable policies are unknown.
	List(context.Context, Scope) ([]Policy, error)
}
