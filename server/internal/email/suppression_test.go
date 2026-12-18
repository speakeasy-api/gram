package email

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestServiceLogsSuppressedPrecheck(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	svc := NewService(slog.New(slog.NewJSONHandler(&output, nil)), newMockSender(t), nil, true, WithEligibility(eligibilityFunc(func(context.Context, string, Template, time.Time) error {
		return checkEligibility(true, false, nil, TeamInvite{}, time.Time{})
	})))
	require.ErrorIs(t, svc.SendForOrganization(t.Context(), "org-example", "recipient@example.com", TeamInvite{}), ErrSuppressed)
	require.Contains(t, output.String(), `"gram.org.id":"org-example"`)
	require.Contains(t, output.String(), `"gram.email.template":"team_invite"`)
	require.Contains(t, output.String(), `"gram.email.outcome":"suppressed"`)
	require.Contains(t, output.String(), `"gram.email.suppression_reason":"manual"`)
	require.NotContains(t, output.String(), "recipient@example.com")
}

type suppressedAdmission struct{ eligibilityFunc }

func (suppressedAdmission) Dispatch(context.Context, string, Template, time.Time, func(context.Context) error) error {
	return checkEligibility(false, true, nil, TeamInvite{}, time.Time{})
}

func TestServiceLogsSuppressedAdmission(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	svc := NewService(slog.New(slog.NewJSONHandler(&output, nil)), newMockSender(t), nil, true, WithEligibility(suppressedAdmission{}))
	require.ErrorIs(t, svc.SendForOrganization(t.Context(), "org-example", "recipient@example.com", TeamInvite{}), ErrSuppressed)
	require.Contains(t, output.String(), `"gram.email.suppression_reason":"trial_demoted"`)
	require.Contains(t, output.String(), `"gram.email.outcome":"suppressed"`)
}

func TestLogSuppressedIgnoresOtherOutcomes(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	LogSuppressed(t.Context(), logger, "org-example", TeamInvite{}, nil)
	LogSuppressed(t.Context(), logger, "org-example", TeamInvite{}, errors.New("provider failure"))
	require.Empty(t, output.String())
}

func TestLogSuppressedHistoricalCutoff(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	now := time.Now()
	err := checkEligibility(false, false, &now, TeamInvite{}, now)
	LogSuppressed(t.Context(), slog.New(slog.NewJSONHandler(&output, nil)), "org-example", TeamInvite{}, err)
	require.Contains(t, output.String(), `"gram.email.suppression_reason":"historical_cutoff"`)
}
