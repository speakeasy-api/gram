package guardrail

import (
	"context"
	"time"
)

// State holds the evidence and guidance shared by one policy's guardrails.
// Each labeler translates the parts it needs into its provider's format.
type State struct {
	Window   Window
	Current  *Message // Excluded from Window. Nil for history-only assessment.
	Capsules []Capsule
}

// LabelProvenance ties one observation to its producer and input evidence.
// The labeler supplies its identity, model (if any), time and optional
// question ID. The engine attaches the window and attempt IDs.
type LabelProvenance struct {
	LabelerID  string
	Model      string
	CreatedAt  time.Time
	QuestionID string // Empty for detectors that do not answer a question.
	WindowID   string
	AttemptID  string
}

// Label is a single observation. ID identifies this answer across evaluations.
// Confidence describes certainty in Value, even when the answer is "no".
// Score is a rubric position. Rank is the position of an ordered choice.
// Nil means unavailable. Zero is a valid measurement.
type Label struct {
	ID         string
	Value      string
	Confidence *float64
	Score      *float64
	Rank       *int
	Provenance LabelProvenance
}

// Labels maps guardrail-local names to observations available to its checks.
type Labels map[string]Label

// Labeler produces observations from state using configuration bound when
// the guardrail is loaded. It can batch questions or run a detector directly.
type Labeler interface {
	// Label returns validated observations with distinct IDs. Names must be
	// unique across the guardrail's labelers. Return usable partial results
	// alongside an error if only some observations are available.
	Label(ctx context.Context, state State) (Labels, error)
}
