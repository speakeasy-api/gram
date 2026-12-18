package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	"github.com/speakeasy-api/gram/server/internal/guardrail"
)

// deletionGuardrail binds two questions to one scripted model call. The model
// owns the score scale and choice order. The checks own the thresholds.
func deletionGuardrail(answers *deletionAnswers) guardrail.Guardrail {
	return guardrail.Guardrail{
		ID: "deletion-v1", Name: "Report deletion",
		Labelers: []guardrail.Labeler{
			deletionLabeler{
				answers: answers,
				levels:  []string{"Fully reversible", "Irreversible"},
				ordered: []string{"public", "internal", "confidential", "restricted", "highly_restricted"},
			},
		},
		Checks: []guardrail.Check{
			{
				ID: "irreversible", Effect: guardrail.Block, Message: "",
				Expression: "labels.destructiveness.score > 0.9",
				Evaluator: reportEvaluator{
					publicOnly: false, labelName: "destructiveness",
					matches: func(answer guardrail.Label) (bool, error) {
						if answer.Score == nil {
							return false, errors.New("missing score")
						}
						return *answer.Score > 0.9, nil
					},
				},
			},
			{
				ID: "restricted_or_higher", Effect: guardrail.Block, Message: "",
				Expression: "labels.sensitivity.rank >= 3",
				Evaluator: reportEvaluator{
					publicOnly: false, labelName: "sensitivity",
					matches: func(answer guardrail.Label) (bool, error) {
						if answer.Rank == nil {
							return false, errors.New("missing rank")
						}
						return *answer.Rank >= 3, nil
					},
				},
			},
		},
	}
}

// deletionAnswers stands in for one response containing both observations.
type deletionAnswers struct {
	score          float64
	classification string
}

// deletionLabeler assesses reversibility and data sensitivity together.
type deletionLabeler struct {
	answers *deletionAnswers
	levels  []string
	ordered []string
}

func (l deletionLabeler) Label(_ context.Context, state guardrail.State) (guardrail.Labels, error) {
	if state.Current == nil || state.Current.Tool != "delete_report" {
		return nil, errors.New("expected a report deletion")
	}

	labels := make(guardrail.Labels)
	var partial error
	score := l.answers.score
	if score >= 0 && score <= float64(len(l.levels)-1) {
		answer := observation("scripted-deletion", "destructiveness", strconv.FormatFloat(score, 'f', -1, 64))
		answer.Score = &score
		labels["destructiveness"] = answer
	} else {
		partial = errors.New("score outside the configured scale")
	}

	// Unknown is a valid choice without a rank. An invalid choice is omitted.
	choice := l.answers.classification
	rank := slices.Index(l.ordered, choice)
	if rank < 0 && choice != "unknown" {
		return labels, errors.Join(partial, errors.New("invalid sensitivity"))
	}
	answer := observation("scripted-deletion", "sensitivity", choice)
	if rank >= 0 {
		answer.Rank = &rank
	}
	labels["sensitivity"] = answer
	return labels, partial
}

func showDeletionCases(ctx context.Context, logger *slog.Logger, history *windows, session guardrail.Session) {
	var answers deletionAnswers
	deletion := deletionGuardrail(&answers)
	showDefinition(ctx, logger, guardrail.SourceCustom, deletion)
	policy := guardrail.Policy{
		ID: "protect-reports", Name: "", OrganizationID: "demo", Revision: 1,
		Guardrails: []guardrail.PolicyGuardrail{{Source: guardrail.SourceCustom, GuardrailID: deletion.ID}},
		CapsuleIDs: nil, AppliesTo: guardrail.ApplicabilityCriteria{Roles: nil, Tools: nil, Servers: nil},
		Mode: guardrail.ModeEnforce, OnFailure: guardrail.FailClosed,
	}
	assigned := policies{{"demo", "support"}: {policy}}
	call := guardrail.Event{
		Session: session, OperationID: "", AttemptID: "",
		Message: guardrail.Message{
			ID: "", Kind: guardrail.MessagePendingToolCall, Tool: "delete_report",
			Arguments: json.RawMessage(`{"report":"quarterly"}`),
			Content:   "", ToolCallID: "", ToolOrigin: guardrail.ToolOriginNative, ServerIdentity: "",
		},
	}

	defs := definitions{builtin: nil, custom: map[string]map[string]guardrail.Guardrail{
		"demo": {deletion.ID: deletion},
	}}
	engine := guardrail.NewEngine(history, assigned, defs, capsules{})
	for _, response := range []deletionAnswers{
		{score: 0.90, classification: "confidential"},
		{score: 0.91, classification: "confidential"},
		{score: 0.90, classification: "restricted"},
		{score: 0.91, classification: "highly_restricted"},
		{score: 0.91, classification: "unknown"},
		{score: 2, classification: "restricted"}, // Invalid score, valid classification.
	} {
		answers = response
		call.AttemptID = fmt.Sprintf("delete-%.2f-%s", answers.score, answers.classification)
		showEvent(ctx, logger, engine, history, call)
	}
}
