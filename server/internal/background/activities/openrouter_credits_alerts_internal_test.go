package activities

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
)

func OpenRouterCreditsAlertGenerationKeyForTest(orgID string, keyType openrouter.KeyType) string {
	return openRouterCreditsAlertGenerationKey(orgID, keyType)
}

func TestHighestCrossedOpenRouterCreditsThreshold_Ladder(t *testing.T) {
	t.Parallel()

	cases := []struct {
		used  float64
		limit int64
		want  int
	}{
		{used: 0, limit: 1000, want: 0},
		{used: 499, limit: 1000, want: 0},
		{used: 500, limit: 1000, want: 50},
		{used: 749.9, limit: 1000, want: 50},
		{used: 750, limit: 1000, want: 75},
		{used: 899, limit: 1000, want: 75},
		{used: 900, limit: 1000, want: 90},
		{used: 999.9, limit: 1000, want: 90},
		{used: 1000, limit: 1000, want: 100},
		{used: 1500, limit: 1000, want: 100},
		{used: 500, limit: 0, want: 0},
		{used: 500, limit: -1, want: 0},
	}

	for _, tc := range cases {
		require.Equal(t, tc.want, highestCrossedOpenRouterCreditsThreshold(tc.used, tc.limit),
			"used=%v limit=%d", tc.used, tc.limit)
	}
}

func TestHighestCrossedAlertThreshold_EscalationModes(t *testing.T) {
	t.Parallel()

	require.Equal(t, int64(100), highestCrossedAlertThreshold(160, false),
		"without escalation the ladder tops out at 100")
	require.Equal(t, int64(150), highestCrossedAlertThreshold(160, true),
		"with escalation each further 50%% adds a rung")
}

func TestOpenRouterCreditsAlertCycleUsesObservationMonth(t *testing.T) {
	t.Parallel()

	require.Equal(t, "2026-07", openRouterCreditsAlertCycle(time.Date(2026, time.July, 31, 23, 30, 0, 0, time.UTC)))
	require.Equal(t, "2026-08", openRouterCreditsAlertCycle(time.Date(2026, time.August, 1, 0, 30, 0, 0, time.UTC)))
	require.Equal(t, "2026-08", openRouterCreditsAlertCycle(time.Date(2026, time.August, 3, 0, 0, 0, 0, time.UTC)))
}

func TestOpenRouterCreditsAlertKeyPreservesLegacyReservationsUntilCapChange(t *testing.T) {
	t.Parallel()

	require.Equal(
		t,
		"openrouter-credits-alert:org_placeholder:chat:90",
		openRouterCreditsAlertKey("org_placeholder", "chat", 90, ""),
	)
	require.Equal(
		t,
		"openrouter-credits-alert:org_placeholder:chat:90:operation_placeholder",
		openRouterCreditsAlertKey("org_placeholder", "chat", 90, "operation_placeholder"),
	)
}

func TestOpenRouterCreditsAlertOccurrenceIdentity(t *testing.T) {
	t.Parallel()
	c := openRouterCreditsAlertCandidate{
		orgID: "org_placeholder", keyType: openrouter.KeyTypeChat, threshold: 90,
		generation: "operation_placeholder", generationAware: true, creditLimit: 200, queuedAt: time.Time{},
	}
	january := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)
	key := openRouterCreditsAlertOccurrenceKey(c, january)
	require.Equal(t, key, openRouterCreditsAlertOccurrenceKey(c, january.Add(24*time.Hour)), "same-month retries keep their durable identity")
	require.NotEqual(t, key, openRouterCreditsAlertOccurrenceKey(c, january.AddDate(0, 1, 0)), "new calendar months are fresh occurrences")
	c.generation = "next_operation_placeholder"
	require.NotEqual(t, key, openRouterCreditsAlertOccurrenceKey(c, january))
	c.generation = "operation_placeholder"
	c.threshold = 100
	require.NotEqual(t, key, openRouterCreditsAlertOccurrenceKey(c, january))
}

func TestCreditsObservationFailsClosedAcrossRollover(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.August, 1, 0, 5, 0, 0, time.UTC)
	require.False(t, validCreditsObservation(time.Time{}, now), "old activity payloads have no trustworthy observation")
	require.False(t, validCreditsObservation(now.Add(-10*time.Minute), now), "July payload cannot become an August occurrence")
	require.False(t, validCreditsObservation(now.Add(time.Minute), now))
	require.True(t, validCreditsObservation(now.Add(-time.Minute), now))
}

// FailCreditsRecipientLookupForTest isolates a batch lookup failure without
// disrupting the independent admission and occurrence database operations.
func FailCreditsRecipientLookupForTest(a *MaybeSendOpenRouterCreditsAlerts) func() {
	original := a.repo
	a.repo = repo.New(failedCreditsRecipientDB{})
	return func() { a.repo = original }
}

type failedCreditsRecipientDB struct{ repo.DBTX }

func (failedCreditsRecipientDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("recipient lookup unavailable")
}
