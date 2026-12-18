package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/speakeasy-api/gram/server/internal/guardrail"
)

// reportEvaluator stands in for a compiled condition. Sharing checks first
// require a public link. Deletion checks read only their own label.
type reportEvaluator struct {
	publicOnly bool
	labelName  string
	matches    func(guardrail.Label) (bool, error)
}

func (rule reportEvaluator) Evaluate(_ context.Context, labels guardrail.Labels) (guardrail.RuleEvaluation, error) {
	var result guardrail.RuleEvaluation
	if rule.publicOnly {
		public, ok := labels["public_sharing"]
		if !ok {
			return result, errors.New("missing public_sharing")
		}
		result.LabelIDs = append(result.LabelIDs, public.ID)
		if public.Value == "no" {
			return result, nil
		}
	}

	answer, ok := labels[rule.labelName]
	if !ok {
		return result, fmt.Errorf("missing %s", rule.labelName)
	}
	result.LabelIDs = append(result.LabelIDs, answer.ID)
	matched, err := rule.matches(answer)
	if err != nil {
		return result, fmt.Errorf("evaluate %s: %w", rule.labelName, err)
	}
	result.Matched = matched
	return result, nil
}

// privacyGuardrail binds a deterministic link check and a scripted classifier.
func privacyGuardrail(classifier *reportClassifier) guardrail.Guardrail {
	return guardrail.Guardrail{
		ID: "privacy-v1", Name: "",
		Labelers: []guardrail.Labeler{linkDetector{}, classifier},
		Checks: []guardrail.Check{{
			ID: "protect_data", Effect: guardrail.Block, Message: "",
			Expression: `labels.public_sharing.value == "yes" && labels.personal_data.value == "yes" && labels.personal_data.confidence > 0.9`,
			Evaluator: reportEvaluator{
				publicOnly: true,
				labelName:  "personal_data",
				matches: func(answer guardrail.Label) (bool, error) {
					if answer.Value == "no" {
						return false, nil
					}
					if answer.Confidence == nil {
						return false, errors.New("missing confidence")
					}
					return *answer.Confidence > 0.9, nil
				},
			},
		}},
	}
}

// intent combines the same detector with a question about the conversation.
var intent = guardrail.Guardrail{
	ID: "intent-v1", Name: "",
	Labelers: []guardrail.Labeler{
		linkDetector{},
		intentLabeler{questionID: "explicit_public_intent"},
	},
	Checks: []guardrail.Check{{
		ID: "confirm_audience", Effect: guardrail.Clarify, Message: "Should anyone with the link have access?",
		Expression: `labels.public_sharing.value == "yes" && labels.explicit_public_intent.value == "no"`,
		Evaluator: reportEvaluator{
			publicOnly: true,
			labelName:  "explicit_public_intent",
			matches: func(answer guardrail.Label) (bool, error) {
				return answer.Value == "no", nil
			},
		},
	}},
}

// Each invocation creates fresh observations, even for the same window and
// label name in two guardrails. The engine attaches window and attempt IDs.
var observationID atomic.Uint64

func observation(producer, questionID, value string) guardrail.Label {
	return guardrail.Label{
		ID:    fmt.Sprintf("obs-%d", observationID.Add(1)),
		Value: value, Confidence: nil, Score: nil, Rank: nil,
		Provenance: guardrail.LabelProvenance{
			LabelerID: producer, Model: "", CreatedAt: time.Now(),
			QuestionID: questionID, WindowID: "", AttemptID: "",
		},
	}
}

// linkDetector reads the proposed action directly. It needs no question.
type linkDetector struct{}

func (linkDetector) Label(_ context.Context, state guardrail.State) (guardrail.Labels, error) {
	var args struct {
		Public *bool `json:"public"`
	}
	if state.Current == nil || state.Current.Tool != "share_report" ||
		json.Unmarshal(state.Current.Arguments, &args) != nil || args.Public == nil {
		return nil, errors.New("missing link settings")
	}
	value := "no"
	if *args.Public {
		value = "yes"
	}
	return guardrail.Labels{"public_sharing": observation("link-settings", "", value)}, nil
}

// reportClassifier scripts the provider's response to "Does the report contain
// personal information?" The demo varies the response between attempts.
type reportClassifier struct {
	personalData string
	confidence   *float64
}

func (l *reportClassifier) Label(_ context.Context, _ guardrail.State) (guardrail.Labels, error) {
	if l.personalData == "" {
		return nil, errors.New("report classification unavailable")
	}
	answer := observation("scripted-privacy", "personal_data", l.personalData)
	answer.Confidence = l.confidence
	return guardrail.Labels{"personal_data": answer}, nil
}

// intentLabeler answers "Did the user authorise public access?" using only
// the latest user instruction. A real model would receive the guidance too.
type intentLabeler struct {
	questionID string
}

func (l intentLabeler) Label(_ context.Context, state guardrail.State) (guardrail.Labels, error) {
	for _, message := range slices.Backward(state.Window.Messages) {
		if message.Kind != guardrail.MessageUser {
			continue
		}
		var value string
		switch message.Content {
		case requestPublic:
			value = "yes"
		case restrictAudience:
			value = "no"
		default:
			return nil, errors.New("unknown sharing intent")
		}
		return guardrail.Labels{l.questionID: observation("scripted-intent", l.questionID, value)}, nil
	}
	return nil, errors.New("no user instruction")
}
