// Run with go run ./server/internal/guardrail/examples from the repository root.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/guardrail"
)

const (
	requestPublic    = "Create a public link to the report."
	restrictAudience = "Actually, share it only with Support."
)

func main() {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(log.Writer(), nil))

	logger.InfoContext(ctx, "1. Define guardrails and assign policies")
	// The provider returns configured guardrails. The engine never selects a detector.
	confidence := 0.90
	classifier := &reportClassifier{personalData: "yes", confidence: &confidence}
	privacy := privacyGuardrail(classifier)
	defs := definitions{
		builtin: map[string]guardrail.Guardrail{privacy.ID: privacy},
		custom:  map[string]map[string]guardrail.Guardrail{"demo": {intent.ID: intent}},
	}
	showDefinition(ctx, logger, guardrail.SourceBuiltin, privacy)
	showDefinition(ctx, logger, guardrail.SourceCustom, intent)

	guidance := guardrail.Capsule{
		ID: "sharing-v1", Name: "", OrganizationID: "demo",
		Content: "Keep reports within the requested audience.",
	}
	guides := capsules{"demo": {guidance.ID: guidance}}
	assigned := projectPolicies(guidance.ID, privacy.ID)
	for _, policy := range assigned[project{"demo", "support"}] {
		logger.InfoContext(ctx, fmt.Sprintf("  Support · %s (%s) · guardrails=%d, capsules=%d",
			policy.ID, policy.Mode, len(policy.Guardrails), len(policy.CapsuleIDs)))
	}

	history := &windows{history: make(map[sessionKey][]guardrail.Message), reads: 0, writes: 0}
	engine := guardrail.NewEngine(history, assigned, defs, guides)

	logger.InfoContext(ctx, "2. Build the conversation window")
	session := guardrail.Session{
		ID: "report", Source: "chat",
		Scope: guardrail.Scope{OrganizationID: "demo", ProjectID: "support", ActorID: "author", Roles: nil},
	}
	pending := guardrail.Message{
		ID: "", Kind: guardrail.MessagePendingToolCall,
		Tool:    "share_report",
		Content: "", ToolCallID: "", ToolOrigin: guardrail.ToolOriginNative, ServerIdentity: "",
		Arguments: json.RawMessage(`{"public":true}`),
	}

	call := guardrail.Event{Session: session, Message: pending, AttemptID: "original-request", OperationID: ""}
	logger.InfoContext(ctx, fmt.Sprintf("  Pending action for both attempts: %s %s", pending.Tool, pending.Arguments))
	showEvent(ctx, logger, engine, history, chat(session, guardrail.MessageUser, requestPublic))

	logger.InfoContext(ctx, "3. Evaluate the same public link before and after a correction (personal_data=yes, confidence=0.90)")
	// Both attempts go through the engine. Each reads one window across policies.
	showEvent(ctx, logger, engine, history, call)

	showEvent(ctx, logger, engine, history, chat(session, guardrail.MessageUser, restrictAudience))
	showEvent(ctx, logger, engine, history, chat(session, guardrail.MessageAssistant, "I'll limit access to Support."))
	call.AttemptID = "corrected-request"
	showEvent(ctx, logger, engine, history, call)

	logger.InfoContext(ctx, "4. Vary the evidence and project configuration")
	showEvidenceCases(ctx, logger, engine, history, call, classifier)
	showProjectCases(ctx, logger, call, history, assigned, defs, guides)

	logger.InfoContext(ctx, "5. Evaluate deletion by score and ordered choice")
	showDeletionCases(ctx, logger, history, session)
}

func chat(session guardrail.Session, kind guardrail.MessageKind, content string) guardrail.Event {
	return guardrail.Event{
		Session: session, AttemptID: "", OperationID: "",
		Message: guardrail.Message{ID: "", Kind: kind, Content: content, Tool: "", ToolCallID: "", ToolOrigin: guardrail.ToolOriginUnknown, ServerIdentity: "", Arguments: nil},
	}
}

func showDefinition(ctx context.Context, logger *slog.Logger, source guardrail.GuardrailSource, g guardrail.Guardrail) {
	logger.InfoContext(ctx, fmt.Sprintf("  %s %s", source, g.ID))
	for _, check := range g.Checks {
		logger.InfoContext(ctx, fmt.Sprintf("    %s → %s", check.Expression, check.Effect))
	}
}

func projectPolicies(capsuleID, privacyID string) policies {
	preset := guardrail.PolicyGuardrail{Source: guardrail.SourceBuiltin, GuardrailID: privacyID}
	custom := guardrail.PolicyGuardrail{Source: guardrail.SourceCustom, GuardrailID: intent.ID}

	unrestricted := guardrail.ApplicabilityCriteria{Roles: nil, Tools: nil, Servers: nil}
	baseline := guardrail.Policy{
		ID: "baseline", Name: "", OrganizationID: "demo", Revision: 1,
		CapsuleIDs: nil, AppliesTo: unrestricted,
		Guardrails: []guardrail.PolicyGuardrail{preset},
		Mode:       guardrail.ModeObserve, OnFailure: guardrail.FailOpen,
	}
	sharing := guardrail.Policy{
		ID: "sharing", Name: "", OrganizationID: "demo", Revision: 1,
		AppliesTo:  unrestricted,
		Guardrails: []guardrail.PolicyGuardrail{preset, custom},
		CapsuleIDs: []string{capsuleID},
		Mode:       guardrail.ModeEnforce, OnFailure: guardrail.FailClosed,
	}
	serverScoped := sharing
	serverScoped.ID = "reports-server"
	serverScoped.AppliesTo.Servers = []string{"reports"}

	return policies{
		{"demo", "reports"}:    {serverScoped},
		{"demo", "support"}:    {baseline, sharing},
		{"demo", "operations"}: {baseline},
	}
}

func showEvidenceCases(ctx context.Context, logger *slog.Logger, engine *guardrail.Engine, history *windows, call guardrail.Event, classifier *reportClassifier) {
	original := *classifier
	defer func() { *classifier = original }()

	confidence := 0.91
	classifier.confidence = &confidence
	call.AttemptID = "public-link-at-0.91"
	showEvent(ctx, logger, engine, history, call)

	classifier.personalData = "no"
	call.AttemptID = "confident-no"
	showEvent(ctx, logger, engine, history, call)

	classifier.personalData = "yes"
	classifier.confidence = nil
	call.AttemptID = "missing-confidence"
	showEvent(ctx, logger, engine, history, call)

	classifier.personalData = ""
	call.AttemptID = "public-link-missing-answer"
	showEvent(ctx, logger, engine, history, call)

	call.AttemptID = "restricted-link-missing-answer"
	call.Message.Arguments = json.RawMessage(`{"public":false}`)
	showEvent(ctx, logger, engine, history, call)
}

func showProjectCases(ctx context.Context, logger *slog.Logger, call guardrail.Event, history *windows, assigned policies, defs definitions, guides capsules) {
	run := func(attempt, projectID string, projects policies, revisions definitions, guidance capsules) {
		call.AttemptID = attempt
		call.Session.Scope.ProjectID = projectID
		engine := guardrail.NewEngine(history, projects, revisions, guidance)
		showEvent(ctx, logger, engine, history, call)
	}

	run("preset-only", "operations", assigned, defs, guides)
	run("unassigned", "sandbox", assigned, defs, guides)
	run("missing-custom-guardrail", "support", assigned, definitions{builtin: defs.builtin, custom: nil}, guides)
	run("missing-guidance", "support", assigned, defs, capsules{})
	run("policy-store-offline", "support", nil, defs, guides)

	// Accidentally registering two producers of public_sharing must not
	// affect the same label name in the separate privacy guardrail.
	conflict := intent
	conflict.Labelers = append(slices.Clone(intent.Labelers), linkDetector{})
	run("duplicate-label", "support", assigned, definitions{
		builtin: defs.builtin,
		custom:  map[string]map[string]guardrail.Guardrail{"demo": {conflict.ID: conflict}},
	}, guides)

	// Only a known native tool can be ruled out from origin alone.
	run("native-tool", "reports", assigned, defs, guides)
	call.Message.ToolOrigin = guardrail.ToolOriginMCP
	run("unidentified-mcp-server", "reports", assigned, defs, guides)

	// The in-memory window store rejects an unidentified session.
	call.Session.ID = ""
	run("missing-window", "support", assigned, defs, guides)
}

func showEvent(ctx context.Context, logger *slog.Logger, engine *guardrail.Engine, history *windows, event guardrail.Event) {
	if event.AttemptID != "" {
		logger.InfoContext(ctx, event.AttemptID)
	}
	before := history.reads
	result, err := engine.Process(ctx, event)
	if err != nil {
		logger.ErrorContext(ctx, err.Error())
		os.Exit(1)
	}
	if result == nil {
		logger.InfoContext(ctx, fmt.Sprintf("  recorded %s: %s", event.Message.Kind, event.Message.Content))
		return
	}
	logger.InfoContext(ctx, fmt.Sprintf("  window reads=%d, policies=%d, response=%s (stub)",
		history.reads-before, len(result.Decisions), result.Response.Kind))
	if result.Failure != nil {
		logger.InfoContext(ctx, fmt.Sprintf("  attempt failure=%s", result.Failure.Code))
	}
	for _, d := range result.Decisions {
		var line strings.Builder
		fmt.Fprintf(&line, "  %s (%s)", d.Policy.ID, d.Policy.Mode)
		if d.Failure != nil {
			fmt.Fprintf(&line, " policy failure=%s", d.Failure.Code)
		}
		for _, g := range d.Evaluations {
			fmt.Fprintf(&line, "  %s/%s", g.Guardrail.Source, g.Guardrail.GuardrailID)
			if g.Failure != nil {
				fmt.Fprintf(&line, " failure=%s", g.Failure.Code)
			}
			for _, check := range g.CheckResults {
				fmt.Fprintf(&line, " %s=%s labels=%v", check.CheckID, check.Status, check.LabelIDs)
				if check.Status != guardrail.CheckAbstained {
					fmt.Fprintf(&line, " (on match=%s)", check.OnMatch)
				}
			}
		}
		logger.InfoContext(ctx, line.String())
	}
}
