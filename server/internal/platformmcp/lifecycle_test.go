package platformmcp

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
)

func TestValidateReadinessAcceptsOnlyRFCStates(t *testing.T) {
	t.Parallel()

	binding := ReadinessBinding{
		ProjectID:                        uuid.New(),
		RegistrationID:                   uuid.New(),
		ProviderAuthorizationFingerprint: "opaque-fingerprint",
	}
	for _, state := range []ReadinessState{
		ReadinessReady,
		ReadinessNeedsProviderSetup,
		ReadinessNeedsGramAuthorization,
		ReadinessNeedsConfiguration,
		ReadinessAuthFailed,
		ReadinessUnreachable,
		ReadinessUnsupported,
		ReadinessUnauthorized,
		ReadinessGuideUnavailable,
		ReadinessDegraded,
	} {
		now := time.Now()
		require.NoError(t, validateReadiness("organization", binding, state, now, now.Add(time.Minute)))
	}
	now := time.Now()
	require.ErrorIs(t, validateReadiness("organization", binding, "unknown", now, now.Add(time.Minute)), ErrReadinessInvalid)
	require.ErrorIs(t, validateReadiness("organization", binding, ReadinessReady, now, time.Time{}), ErrReadinessInvalid)
	require.ErrorIs(t, validateReadiness("organization", binding, ReadinessReady, now, now), ErrReadinessInvalid)
}

func TestReadinessFromRowTreatsExpiryAsFreshnessNotState(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	row := platformrepo.PlatformMcpReadiness{
		ID:             uuid.New(),
		ProjectID:      uuid.New(),
		RegistrationID: uuid.New(),
		State:          string(ReadinessReady),
		CheckedAt:      pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true},
		ExpiresAt:      pgtype.Timestamptz{Time: now.Add(-time.Second), Valid: true},
	}

	readiness := readinessFromRow(row, now)
	require.Equal(t, ReadinessReady, readiness.State)
	require.False(t, readiness.Fresh)
}
