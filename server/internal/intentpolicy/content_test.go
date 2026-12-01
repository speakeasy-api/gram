package intentpolicy_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/intentpolicy"
)

// maskRedactor masks the word "secret", fails on the word "explode" and
// counts its scans.
type maskRedactor struct{ scans *int }

func (m maskRedactor) Text(_ context.Context, text string) (string, bool, error) {
	*m.scans++
	if strings.Contains(text, "explode") {
		return "", false, errors.New("scan failed")
	}
	masked := strings.ReplaceAll(text, "secret", "[REDACTED]")
	return masked, masked != text, nil
}

func contentAssessment(messageID uuid.UUID, args string) intentpolicy.Assessment {
	action := bashCall("ls")
	action.MessageID = messageID
	action.Arguments = json.RawMessage(args)
	return intentpolicy.Assessment{Action: action, Labels: intentpolicy.LabelSet{}, Decision: intentpolicy.DecisionPermit, DecidedBy: nil, Outcomes: nil, EvaluatorError: "", Usage: intentpolicy.Usage{}, Descriptor: intentpolicy.Descriptor{}}
}

func TestContentMaskerAttachesMaskedContent(t *testing.T) {
	t.Parallel()

	scans := 0
	messageID := uuid.New()
	rows := []intentpolicy.MessageRow{{ID: messageID, Role: "assistant", Content: "using my secret", Model: "m"}}
	masker := intentpolicy.NewContentMasker(maskRedactor{scans: &scans}, rows)

	g := intentpolicy.DefaultGuardrail()
	first := contentAssessment(messageID, `{"token":"secret"}`)
	r := intentpolicy.Record(transcriptContext(), g, first)
	require.NoError(t, masker.Attach(t.Context(), r, first))
	require.Equal(t, "using my [REDACTED]", r.GetMessage().GetContent())
	require.Equal(t, int64(len("using my secret")), r.GetMessage().GetContentBytes())
	require.Equal(t, "m", r.GetMessage().GetModel())
	require.JSONEq(t, `{"token":"[REDACTED]"}`, r.GetToolCall().GetArguments())
	require.True(t, r.GetRedacted())
	require.False(t, r.GetWithheld())

	second := contentAssessment(messageID, `{"command":"ls"}`)
	r2 := intentpolicy.Record(transcriptContext(), g, second)
	require.NoError(t, masker.Attach(t.Context(), r2, second))
	require.Equal(t, "using my [REDACTED]", r2.GetMessage().GetContent())
	require.Equal(t, 3, scans, "the shared message is scanned once")
}

func TestContentMaskerWithholdsOnScanFailure(t *testing.T) {
	t.Parallel()

	scans := 0
	messageID := uuid.New()
	masker := intentpolicy.NewContentMasker(maskRedactor{scans: &scans}, []intentpolicy.MessageRow{{ID: messageID, Role: "assistant", Content: "fine"}})
	a := contentAssessment(messageID, `{"command":"explode"}`)
	r := intentpolicy.Record(transcriptContext(), intentpolicy.DefaultGuardrail(), a)
	require.NoError(t, masker.Attach(t.Context(), r, a))
	require.True(t, r.GetWithheld())
	require.False(t, r.GetRedacted())
	require.False(t, r.GetToolCall().HasArguments())
	require.False(t, r.GetMessage().HasContent(), "a failed scan withholds the message text too")
	require.Equal(t, int64(4), r.GetMessage().GetContentBytes())
}

func TestContentMaskerTruncatesOnRuneBoundary(t *testing.T) {
	t.Parallel()

	scans := 0
	messageID := uuid.New()
	content := strings.Repeat("é", intentpolicy.MaxExportedContentBytes) // 2 bytes each
	masker := intentpolicy.NewContentMasker(maskRedactor{scans: &scans}, []intentpolicy.MessageRow{{ID: messageID, Role: "assistant", Content: content}})
	a := contentAssessment(messageID, `{}`)
	r := intentpolicy.Record(transcriptContext(), intentpolicy.DefaultGuardrail(), a)
	require.NoError(t, masker.Attach(t.Context(), r, a))
	require.True(t, r.GetMessage().GetContentTruncated())
	require.LessOrEqual(t, len(r.GetMessage().GetContent()), intentpolicy.MaxExportedContentBytes)
	require.True(t, strings.HasSuffix(r.GetMessage().GetContent(), "é"))
}

func transcriptContext() intentpolicy.RecordContext {
	return intentpolicy.RecordContext{
		AnalysisID:     uuid.New(),
		OrganizationID: "org",
		ProjectID:      uuid.New(),
		UserID:         "user",
		UserEmail:      "",
		Generation:     2,
		TriggerKind:    intentpolicy.TriggerDashboard,
		RequestedAt:    time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		EvaluatedAt:    time.Date(2026, 12, 1, 9, 0, 1, 0, time.UTC),
	}
}
