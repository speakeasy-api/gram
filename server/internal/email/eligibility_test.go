package email

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/resend"
	"github.com/stretchr/testify/require"
)

type eligibilityFunc func(context.Context, string, Template, time.Time) error

func (f eligibilityFunc) Check(ctx context.Context, org string, template Template, queued time.Time) error {
	return f(ctx, org, template, queued)
}

type disguisedException struct{ TeamInvite }

func (disguisedException) Key() TemplateKey { return TemplateKeyAccessPaused }

func TestSuppressionTemplateInventory(t *testing.T) {
	t.Parallel()

	for _, template := range RegisteredTemplates {

		expected := template.Key() == TemplateKeyAccessPaused || template.Key() == TemplateKeyLeakedAPIKeyRevoked || template.Key() == TemplateKeyPaygActivated
		require.Equal(t, expected, suppressionException(template))
		err := checkEligibility(true, true, nil, template, time.Time{})
		if expected {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, ErrSuppressed)
		}
	}
	require.False(t, suppressionException(disguisedException{}))
	require.True(t, suppressionException(&AccessPaused{}))
	require.True(t, suppressionException(&PaygActivated{}))
	require.True(t, suppressionException(&LeakedAPIKeyRevoked{}))
}

func TestSuppressionCutoff(t *testing.T) {
	t.Parallel()

	cutoff := time.Now()
	for _, queued := range []time.Time{cutoff.Add(-time.Second), cutoff} {
		require.ErrorIs(t, checkEligibility(false, false, &cutoff, TeamInvite{}, queued), ErrSuppressed)
	}
	require.NoError(t, checkEligibility(false, false, &cutoff, TeamInvite{}, cutoff.Add(time.Second)))
	require.NoError(t, checkEligibility(false, false, &cutoff, TeamInvite{}, time.Time{}))
	require.ErrorIs(t, checkEligibility(true, false, nil, TeamInvite{}, time.Time{}), ErrSuppressed)
	require.ErrorIs(t, checkEligibility(false, true, nil, TeamInvite{}, time.Time{}), ErrSuppressed)
}

func TestServicePolicyBeforeLoops(t *testing.T) {
	t.Parallel()
	testServicePolicyBeforeProvider(t, "loops")
}
func TestServicePolicyBeforeResend(t *testing.T) {
	t.Parallel()
	testServicePolicyBeforeProvider(t, "resend")
}
func testServicePolicyBeforeProvider(t *testing.T, provider string) {
	t.Helper()
	calls := 0
	queued := time.Now().Add(-time.Hour)
	ctx := WithQueuedAt(t.Context(), queued)
	decision := ErrSuppressed
	option := WithEligibility(eligibilityFunc(func(_ context.Context, org string, template Template, got time.Time) error {
		calls++
		require.Equal(t, "org-example", org)
		require.Equal(t, queued, got)
		return decision
	}))
	var svc *Service
	if provider == "loops" {
		svc = NewService(testenv.NewLogger(t), newMockSender(t), nil, true, option)
	} else {
		svc = NewResendService(testenv.NewLogger(t), resendSenderFunc(func(context.Context, resend.SendInput) error {
			require.FailNow(t, "suppressed email reached provider")
			return nil
		}), nil, "", "", true, option)
	}
	require.ErrorIs(t, svc.Send(ctx, "person@example.com", TeamInvite{}), ErrMissingOrganization)
	require.ErrorIs(t, svc.SendIdempotent(ctx, "person@example.com", "key", TeamInvite{}), ErrMissingOrganization)
	require.Zero(t, calls)
	require.ErrorIs(t, svc.SendForOrganization(ctx, "org-example", "person@example.com", TeamInvite{}), ErrSuppressed)
	decision = errors.New("database unavailable")
	require.ErrorIs(t, svc.SendIdempotentForOrganization(ctx, "org-example", "person@example.com", "key", TeamInvite{}), decision)
	require.Equal(t, 2, calls)
}

type errorEligibilityDB struct {
	eligibilityDB
	calls int
	err   error
}

func (d *errorEligibilityDB) QueryRow(context.Context, string, ...any) pgx.Row {
	d.calls++
	return errorEligibilityRow{d.err}
}

type errorEligibilityRow struct{ err error }

func (r errorEligibilityRow) Scan(...any) error { return r.err }

func TestDatabaseEligibilityFailsClosed(t *testing.T) {
	t.Parallel()

	for _, err := range []error{pgx.ErrNoRows, errors.New("database unavailable")} {
		db := &errorEligibilityDB{err: err}
		policy := NewDatabaseEligibility(db)
		require.ErrorIs(t, policy.Check(t.Context(), "", AccessPaused{}, time.Time{}), ErrMissingOrganization)
		require.Zero(t, db.calls)
		require.ErrorIs(t, policy.Check(t.Context(), "org-example", TeamInvite{}, time.Time{}), err)
	}
}

func TestServiceCheckEligibilityPreservesQueuedTime(t *testing.T) {
	t.Parallel()
	queuedAt := time.Now().Add(-time.Hour)
	calls := 0
	svc := NewService(testenv.NewLogger(t), newMockSender(t), nil, true, WithEligibility(eligibilityFunc(func(_ context.Context, orgID string, template Template, observed time.Time) error {
		calls++
		require.Equal(t, "org-example", orgID)
		require.Equal(t, TemplateKeyTeamInvite, template.Key())
		require.Equal(t, queuedAt, observed)
		return ErrSuppressed
	})))
	err := svc.CheckEligibility(WithQueuedAt(t.Context(), queuedAt), "org-example", TeamInvite{})
	require.ErrorIs(t, err, ErrSuppressed)
	require.Equal(t, 1, calls)
}

func TestServiceCheckEligibilityRejectsMissingOrganization(t *testing.T) {
	t.Parallel()
	svc := NewService(testenv.NewLogger(t), newMockSender(t), nil, true, WithEligibility(eligibilityFunc(func(context.Context, string, Template, time.Time) error {
		require.FailNow(t, "missing organization reached policy")
		return nil
	})))
	require.ErrorIs(t, svc.CheckEligibility(t.Context(), "", TeamInvite{}), ErrMissingOrganization)
}

func TestServiceCheckEligibilityWithoutPolicy(t *testing.T) {
	t.Parallel()
	svc := NewService(testenv.NewLogger(t), newMockSender(t), nil, true)
	require.NoError(t, svc.CheckEligibility(t.Context(), "org-example", TeamInvite{}))
}

func TestServiceCheckEligibilityFailsClosed(t *testing.T) {
	t.Parallel()
	lookupErr := errors.New("database unavailable")
	svc := NewService(testenv.NewLogger(t), newMockSender(t), nil, true, WithEligibility(eligibilityFunc(func(_ context.Context, _ string, _ Template, queuedAt time.Time) error {
		require.True(t, queuedAt.IsZero())
		return lookupErr
	})))
	require.ErrorIs(t, svc.CheckEligibility(t.Context(), "org-example", TeamInvite{}), lookupErr)
}

func TestDatabaseEligibilityExceptionsDoNotAcquireDatabase(t *testing.T) {
	t.Parallel()

	for _, template := range []Template{AccessPaused{}, LeakedAPIKeyRevoked{}, PaygActivated{}} {
		policy := NewDatabaseEligibility(nil)
		require.NoError(t, policy.Check(t.Context(), "org-example", template, time.Time{}))
		sent := false
		require.NoError(t, policy.Dispatch(t.Context(), "org-example", template, time.Time{}, func(context.Context) error { sent = true; return nil }))
		require.True(t, sent)
	}
}
