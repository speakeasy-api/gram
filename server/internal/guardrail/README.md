# Intent-based guardrails

An intent-based policy asks whether an agent's proposed action fits the task the
user authorised and the organisation's guidance. [Engine.Process](engine.go)
records conversation events and assesses pending actions separately.

**This package is an inactive scaffold.** Only the [examples](examples/) call it.
There is no hook integration, persistent store, model call, CEL execution or
enforcement. The diagrams show the proposed flow. [Implementation status](#implementation-status)
describes what runs today.

## From organisation guidance to a decision

A user asks for a public link to a report, then changes the request to
“Actually, share it only with Support.” The agent proposes the same public
link again. What changed between the two attempts?

### What the organisation configures

An **intent capsule** gives the labeler guidance that applies across tasks.
In this example the organisation writes “Keep reports within the requested
audience.” The conversation tells the labeler who that audience is.

The organisation can adopt a built-in **guardrail** or create one from scratch.
A guardrail groups configured **labelers** and **checks**. An administrator
can write questions with yes/no, choice or score answers, or enable a detector
that reads tool arguments directly. Each check pairs a boolean CEL expression
with an effect to apply on a match, such as observe, clarify or block.

Before a guardrail revision becomes active, the proposed compiler turns each
expression into a reusable rule evaluator. It knows the fields a label can
have. When loading the guardrail, the provider binds each question or detector
configuration to its implementation. The engine receives a ready-to-run guardrail.

A **policy** ties one or more guardrails and optional capsules to selected
projects. It can narrow applicability by role, tool or server. It also sets
whether to observe or enforce matches and whether to fail open or closed
when evaluation fails. The Support project combines a built-in privacy
guardrail and a custom intent guardrail under one sharing policy.

### What happens during a conversation

The engine records messages, completed tool calls and results as history.
When the agent proposes a tool call, the engine selects applicable policies
and reads one frozen window of earlier context for the attempt. The proposed
call stays separate so it cannot be mistaken for something that already happened.

For each policy, the engine assembles the window, proposed call and capsules
into one `State`. Each guardrail's labelers receive that state. **This is when
labels are created.** The link detector reads the same public flag on both
attempts. The answer to “Did the user authorise public access?” changes from
yes to no after the correction.

Each rule evaluator reads its guardrail’s labels and reports whether it
matched and which observations it used. The intent check now matches and
calls for clarification. If the privacy check also matches, the proposed
resolver would retain both results and block in enforce mode.

The engine groups check results by guardrail and policy, then returns one
response for the attempt. The scaffold records the evidence and always
returns `continue`.

## Run the examples

From the repository root, run `go run ./server/internal/guardrail/examples`.
The [example program](examples/main.go) uses [in-memory stores](examples/memory.go)
to replay the sharing scenario and vary the evidence and policy assignments.

| Scenario                                        | What to look for                                                                                                             |
| ----------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| Support                                         | Both policies share one window read. The correction and assistant reply appear in history. The proposed link stays separate. |
| Operations                                      | Only the built-in privacy guardrail applies. It needs no capsule.                                                            |
| Unassigned project vs. unavailable policy store | Both skip the window read. Only the outage produces a selection failure.                                                     |
| Missing custom guardrail                        | The built-in guardrail retains its place alongside the failed lookup.                                                        |
| Missing guidance                                | The sharing policy fails and retains both check effects. The baseline still runs.                                            |
| Missing window                                  | Both policies record a context failure. Known checks retain their effects without running the labeler.                       |
| Server restriction                              | A native tool is skipped. An unidentified MCP server leaves the policy unresolved.                                           |

In the [sharing example](examples/sharing.go), each guardrail runs its own
link detector. Privacy also runs a scripted report classifier. Intent reads
the latest user instruction. Both guardrails can use `public_sharing` because
each has its own label map. The `duplicate-label` scenario configures two link
detectors **inside Intent**. Only Intent loses the ambiguous label.

| Proposed link | User instruction | Personal data | Confidence | Privacy check | Intent check |
| ------------- | ---------------- | ------------- | ---------- | ------------- | ------------ |
| Public        | Public link      | Yes           | 0.90       | Abstained     | Abstained    |
| Public        | Support only     | Yes           | 0.90       | Abstained     | Matched      |
| Public        | Support only     | Yes           | 0.91       | Matched       | Matched      |
| Public        | Support only     | No            | 0.91       | Abstained     | Matched      |
| Public        | Support only     | Yes           | Missing    | Failed        | Matched      |
| Public        | Support only     | Missing       | Missing    | Failed        | Matched      |
| Restricted    | Support only     | Missing       | Missing    | Abstained     | Abstained    |

### Score and ordered choice

The [deletion example](examples/deletion.go) runs two checks against the same
proposed `delete_report` call. The labeler scores how difficult the deletion
would be to undo, from 0 (fully reversible) to 1 (irreversible). It also
classifies the report and supplies the zero-based rank of that choice.

| Score | Sensitivity       | Rank  | `score > 0.9` | `rank >= 3` |
| ----- | ----------------- | ----- | ------------- | ----------- |
| 0.90  | confidential      | 2     | Abstained     | Abstained   |
| 0.91  | confidential      | 2     | Matched       | Abstained   |
| 0.90  | restricted        | 3     | Abstained     | Matched     |
| 0.91  | highly_restricted | 4     | Matched       | Matched     |
| 0.91  | unknown           | Unset | Matched       | Failed      |
| 2.00  | restricted        | 3     | Failed        | Matched     |

Both checks specify `block`. An uncertain classification keeps its string
value and has no rank. Only the check that reads the missing rank fails.
In the final row, the scripted provider returns a score outside the scale.
The labeler returns an error alongside the valid sensitivity label, so the
rank check can still match.

## Responsibilities

| Component                     | Responsibility                                                                                       |
| ----------------------------- | ---------------------------------------------------------------------------------------------------- |
| [WindowStore](window.go)      | Record conversation events and return one bounded view of session history for an action.             |
| [Event](window.go)            | Carry one message, its session and any attempt or operation IDs.                                     |
| [Message](window.go)          | Distinguish a pending tool call from recorded messages, calls and results by kind.                   |
| [Labeler](label.go)           | Produce one or more observations from state using its own configuration.                             |
| [Label](label.go)             | Record a string answer, optional confidence, score or rank, and the evidence it came from.           |
| [RuleCompiler](cel.go)        | Prepare a boolean expression against the fixed label schema before activation.                       |
| [RuleEvaluator](guardrail.go) | Evaluate a condition and identify the observations it read.                                          |
| [Check](guardrail.go)         | Pair a rule with the effect to apply on a match, such as observe, clarify or block.                  |
| [Guardrail](guardrail.go)     | Bind configured labelers and checks in one immutable revision.                                       |
| [Capsule](policy.go)          | Supply organisation guidance shared by every guardrail in a policy.                                  |
| [Policy](policy.go)           | Group guardrails that share applicability criteria, guidance, enforcement mode and failure handling. |
| [PolicyDecision](decision.go) | Preserve each guardrail's evidence and failures for one policy revision.                             |
| [Engine](engine.go)           | Select policies, assemble state, coordinate evaluation and return one response per attempted action. |

## How a policy is composed

```mermaid
erDiagram
    PROJECT ||--o{ ASSIGNMENT : has
    POLICY ||--o{ ASSIGNMENT : applies_through
    POLICY ||--|{ POLICY_GUARDRAIL : selects
    POLICY_GUARDRAIL }o--|| GUARDRAIL : pins
    POLICY }o--o{ CAPSULE : uses
    GUARDRAIL ||--o{ LABELER : configures
    GUARDRAIL ||--|{ CHECK : defines
    CHECK ||--|| RULE_EVALUATOR : uses
```

A policy can combine a built-in guardrail with a custom one. Each
`PolicyGuardrail` identifies the source and the immutable revision ID.
The provider uses that source for lookup and scopes custom definitions to
the authenticated organisation. Publishing a new revision gives it a new ID,
so projects can adopt it independently. Capsule IDs also pin immutable revisions.

For example, a user asks to share a report with Support. The agent proposes
creating a public link. One policy could apply both of these checks to the call.

The **built-in privacy** check would block a public link when the labeler
answers yes to the personal data question with confidence above 0.9.

```cel
labels.public_sharing.value == "yes" &&
labels.personal_data.value == "yes" &&
labels.personal_data.confidence > 0.9
```

The **custom intent** check would ask for clarification when the user
has not authorised public access to this particular report.

```cel
labels.public_sharing.value == "yes" &&
labels.explicit_public_intent.value == "no"
```

When the user limits sharing to Support and the classifier reports personal
data with confidence 0.91, both checks match for a proposed public link.
In observe mode the resolver would record both and let the call continue.

## Evaluation lifecycle

### Recording a message

```mermaid
sequenceDiagram
    participant H as Caller
    participant E as Engine
    participant W as WindowStore
    H->>E: Process an event with a recorded message
    E->>W: Append message or tool result
    W-->>E: Success or error
    E-->>H: No evaluation, append error if any
```

The caller supplies one `Event`. The engine uses `Message.Kind` to decide what
to do. A recorded `MessageToolCall` belongs to history. Only
`MessagePendingToolCall` starts an assessment. Unknown kinds return an error.

The tool call and its result carry the same `Message.ToolCallID` when available.
This lets a labeler pair results with invocations after a window read.
`ToolOrigin` distinguishes native tools from MCP tools even when the server
identity is unavailable. A future adapter should supply a credential-free key
that distinguishes endpoints on the same host.

A window can contain a running summary, recent messages or both. A store may
persist updates asynchronously. Later appends must leave an already returned
window unchanged.

### Assessing a pending tool call

```mermaid
sequenceDiagram
    participant H as Caller
    participant E as Engine
    participant P as PolicyProvider
    participant W as WindowStore
    participant C as CapsuleProvider
    participant G as GuardrailProvider
    participant L as Labeler
    participant R as RuleEvaluator
    H->>E: Process an event with MessagePendingToolCall
    E->>P: List policies for authenticated scope
    P-->>E: Assigned policies
    E->>E: Check role, tool and server
    opt At least one policy applies
        E->>W: Read one window for this call
        W-->>E: Frozen history
        loop Each applicable policy
            E->>C: Get each pinned capsule
            E->>G: Load selected guardrails with configured labelers and checks
            loop Each loaded guardrail
                loop Each configured labeler
                    E->>L: Pass the policy's state
                    L-->>E: Named labels and any error
                end
                loop Each check
                    E->>R: Evaluate this guardrail's labels
                    R-->>E: Match, no match or error, with IDs of labels read
                end
            end
            E->>E: Collect guardrail evaluations in a policy decision
        end
    end
    E-->>H: ActionEvaluation with one response
```

The provider calls mark where implementations can read configuration and
session history. A built-in definition can come from code. The engine has no
database dependency.

## Design decisions

**Why pass structured state?** The engine assembles `State` from the window,
current message and policy capsules. The window always excludes `Current`.
A nil `Current` represents a history-only assessment. Each labeler translates the parts it needs into its
provider's format. A model might consume the conversation and guidance, while
a detector might inspect only the outgoing payload.

**Who selects a labeler?** The guardrail provider binds implementations when
it loads a revision. A built-in can construct them in Go. A future custom
provider will translate stored configuration into the same interface. For
example, a model can own a list of questions and their scoring criteria,
while a detector can own the entity types to look for. A check decides which
values warrant a block. The engine never infers a provider from a label name.

**Where does batching happen?** One call to `Label(ctx, state)` can yield
several observations. The deletion labeler produces both a score and an
ordered choice in one call. The engine invokes each configured labeler once
per guardrail evaluation. It does not combine requests across guardrails.

**What does the compiler know?** The [compiler interface](cel.go) accepts an
expression and a context. A future CEL implementation will check the expression
against one schema and require a boolean result. It cannot tell whether this
guardrail produces a particular label or supplies a score for it. The provider
returns prepared rules so compilation stays outside the evaluation path.

| CEL field    | Meaning                                                                           |
| ------------ | --------------------------------------------------------------------------------- |
| `value`      | String answer, including `"yes"` or `"no"` for a boolean question.                |
| `confidence` | Optional certainty in the answer, from 0 to 1. A confident "no" still means no.   |
| `score`      | Optional numeric position on a scoring rubric, such as 0.95 on a two-level scale. |
| `rank`       | Zero-based position in the ordered choices. Uncertain options have no rank.       |

The labeler validates its answers and derives any rank from the ordered
choices. If two labelers in a guardrail supply the same name, the engine
records a configuration failure and withholds that name from all checks.
Other labels remain available.

**How do we trace a match?** A check records the observation IDs it actually
read. Each ID identifies a label in that guardrail evaluation. The labeler
records the producer, time, optional model and question ID when applicable.
The engine attaches the window and attempt IDs. The window identifies the session and the messages
visible at that point. The in-memory example keeps no permanent audit log.

**How do partial failures work?** Missing metadata differs from zero. When
a link is restricted, the privacy rule reads only `public_sharing` and
abstains. For a public link with a positive personal data answer, missing
confidence fails the privacy check. Both observations remain traceable.
The intent check can still match.

[Decision records](decision.go) preserve failures at the level they affect.
An unavailable guardrail leaves sibling evaluations intact. A missing required
capsule affects the whole policy. Failure to list policies affects the attempt
and is distinguishable from a project with no assignments.

If the window, guidance or applicability is unresolved, the engine still loads
guardrail definitions to record each failed check and its configured effect.
If a definition is unavailable, `FailureGuardrailUnavailable` marks its effects
as unknown. The proposed resolver would apply the enforcing policy's failure
mode in that case. Known observation failures alone would always continue.

## Implementation status

The engine dispatches events through the supplied interfaces. It reads the
window once when policies apply and preserves guardrail selection order.
`EmptyPolicyProvider` returns no assignments. Native tools skip server-scoped policies.
Other restrictions record a configuration failure pending full matching.

The engine preserves usable partial answers and records each rule's match,
abstention or failure.
The examples use scripted answers and Go rules in place of a model and CEL.
`PolicyDecision.Outcome` still returns `DecisionError` and response resolution
always returns `ResponseContinue`.
