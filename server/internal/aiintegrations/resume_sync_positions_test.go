package aiintegrations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/ai_integrations"
	"github.com/speakeasy-api/gram/server/internal/aiintegrations/timewindowpoller"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// An admin re-entering a key that can no longer be read gets a new config.
// These tests check that its schedules resume where the old config stopped,
// and that every other save starts over exactly as before.

func TestReenteringAnUnreadableCursorKeyResumesWhereTheOldKeyStopped(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderCursor, "cursor-key", nil))

	// The old schedule is part way through a window and has a failure on record.
	watermark := time.Now().UTC().Add(-36 * time.Hour).Truncate(time.Second)
	checkpoint := timewindowpoller.PartialCheckpoint(watermark, watermark, watermark.Add(time.Hour), "3")
	syncID := findSyncSchedule(t, ctx, service.store, oldID, ScheduleCursor).ID
	require.NoError(t, service.store.RecordUsagePollSuccess(ctx, syncID, ScheduleCursor, watermark.Add(-time.Hour), ""))
	require.NoError(t, service.store.AdvanceWatermark(ctx, syncID, checkpoint))
	require.NoError(t, service.store.RecordSchedulePollFailure(ctx, oldID, ScheduleCursor, time.Now(), errors.New("placeholder failure"), 0))
	plantPlatformKey(t, conn, oldID, "old-cursor-key")
	old := allSyncRows(t, conn, oldID)

	newID := saveIntegration(t, ctx, service, keyPayload(ProviderCursor, "new-cursor-key", nil))
	require.NotEqual(t, oldID, newID)

	resumed := allSyncRows(t, conn, newID)
	requireSamePosition(t, old[ScheduleCursor], resumed[ScheduleCursor])
	requireFreshState(t, resumed[ScheduleCursor])
	require.Equal(t, map[string]string{ScheduleCursor: "pending"}, scheduleStatuses(t, ctx, service, ProviderCursor))

	// The poller reads the old window and page, not a new lookback.
	cfg, err := service.store.GetUsagePollConfig(ctx, newID, ScheduleCursor)
	require.NoError(t, err)
	require.Equal(t, checkpoint, cfg.PollCheckpoint)
	require.True(t, watermark.Equal(cfg.PollWatermarkAt))
}

func TestReenteringAnUnreadableAnthropicKeyResumesAllThreeSchedules(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
	addAnthropicProgress(t, ctx, service.store, oldID)
	plantPlatformKey(t, conn, oldID, "old-anthropic-key")
	old := allSyncRows(t, conn, oldID)

	newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", nil))

	resumed := allSyncRows(t, conn, newID)
	require.Equal(t, "chats:chat-placeholder", resumed[ScheduleAnthropicCompliance].LastCursorID.String)
	for _, sched := range syncSchedulesFor(ProviderAnthropicCompliance) {
		requireSamePosition(t, old[sched.schedule], resumed[sched.schedule])
		requireFreshState(t, resumed[sched.schedule])
	}
}

func TestReenteringAnUnreadableChatGPTKeyResumesBothSchedules(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderChatGPTCompliance, "chatgpt-key", conv.PtrEmpty(testWorkspaceID)))

	watermark := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	conversations := findSyncSchedule(t, ctx, service.store, oldID, ScheduleChatGPTCompliance).ID
	require.NoError(t, service.store.AdvanceWatermark(ctx, conversations, timewindowpoller.PartialCheckpoint(watermark, watermark, watermark.Add(time.Hour), watermark.Add(30*time.Minute).Format(time.RFC3339))))
	sessions := findSyncSchedule(t, ctx, service.store, oldID, ScheduleCodexCloudSessions).ID
	require.NoError(t, service.store.AdvanceWatermark(ctx, sessions, timewindowpoller.CompletedCheckpoint(watermark.Add(time.Hour))))
	require.NoError(t, service.store.RecordSchedulePollSuccess(ctx, oldID, ScheduleCodexCloudSessions, time.Now()))
	plantPlatformKey(t, conn, oldID, "old-chatgpt-key")
	old := allSyncRows(t, conn, oldID)

	newID := saveIntegration(t, ctx, service, keyPayload(ProviderChatGPTCompliance, "new-chatgpt-key", nil))

	resumed := allSyncRows(t, conn, newID)
	for _, sched := range syncSchedulesFor(ProviderChatGPTCompliance) {
		requireSamePosition(t, old[sched.schedule], resumed[sched.schedule])
		requireFreshState(t, resumed[sched.schedule])
	}
}

func TestReenteringAnUnreadableGeminiKeyResumesFromTheExportCursor(t *testing.T) {
	t.Parallel()

	ctx, service, _, _, _ := newGeminiSetupTestService(t)
	conn := service.db
	oldID := saveIntegration(t, ctx, service, geminiUpsert(geminiTestServiceAccount(t), conv.PtrEmpty("admin@example.com"), conv.PtrEmpty("id:root"), nil))
	addGeminiProgress(t, ctx, service.store, oldID)
	plantPlatformKey(t, conn, oldID, "old-gemini-key")
	old := allSyncRows(t, conn, oldID)

	newID := saveIntegration(t, ctx, service, geminiUpsert(geminiTestServiceAccount(t), nil, nil, nil))

	resumed := allSyncRows(t, conn, newID)
	require.JSONEq(t, `{"export_id":"export-placeholder"}`, resumed[ScheduleGeminiCompliance].LastCursorID.String)
	requireSamePosition(t, old[ScheduleGeminiCompliance], resumed[ScheduleGeminiCompliance])
	requireFreshState(t, resumed[ScheduleGeminiCompliance])
}

func TestReenteringAnUnreadableKeyForANewScopeStartsOverAsBefore(t *testing.T) {
	t.Parallel()

	t.Run("a different external organization", func(t *testing.T) {
		t.Parallel()

		ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
		oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
		addAnthropicProgress(t, ctx, service.store, oldID)
		plantPlatformKey(t, conn, oldID, "old-anthropic-key")

		savedFrom := time.Now()
		newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", conv.PtrEmpty("org-other-placeholder")))
		requireStartedOver(t, allSyncRows(t, conn, newID), ProviderAnthropicCompliance, savedFrom, time.Now())
	})

	t.Run("a different Gemini org unit", func(t *testing.T) {
		t.Parallel()

		ctx, service, _, _, _ := newGeminiSetupTestService(t)
		conn := service.db
		oldID := saveIntegration(t, ctx, service, geminiUpsert(geminiTestServiceAccount(t), conv.PtrEmpty("admin@example.com"), conv.PtrEmpty("id:root"), nil))
		addGeminiProgress(t, ctx, service.store, oldID)
		plantPlatformKey(t, conn, oldID, "old-gemini-key")

		savedFrom := time.Now()
		newID := saveIntegration(t, ctx, service, geminiUpsert(geminiTestServiceAccount(t), nil, conv.PtrEmpty("id:sales"), nil))
		requireStartedOver(t, allSyncRows(t, conn, newID), ProviderGeminiCompliance, savedFrom, time.Now())
	})
}

func TestChangingAReadableKeyStartsOverAsBefore(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
	addAnthropicProgress(t, ctx, service.store, oldID)

	savedFrom := time.Now()
	newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", nil))
	requireStartedOver(t, allSyncRows(t, conn, newID), ProviderAnthropicCompliance, savedFrom, time.Now())
}

func TestSchedulesWithNoProgressOrOlderThanThirtyDaysAreNotResumed(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))

	// anthropic_compliance never ran: it has only the time the config was
	// saved. The cost report stopped 31 days ago. The usage report is recent.
	usage := findSyncSchedule(t, ctx, service.store, oldID, ScheduleAnthropicAnalyticsUsage).ID
	require.NoError(t, service.store.AdvanceWatermark(ctx, usage, timewindowpoller.CompletedCheckpoint(time.Now().UTC().Add(-48*time.Hour))))
	cost := findSyncSchedule(t, ctx, service.store, oldID, ScheduleAnthropicAnalyticsCost).ID
	require.NoError(t, service.store.AdvanceWatermark(ctx, cost, timewindowpoller.CompletedCheckpoint(time.Now().UTC().Add(-31*24*time.Hour))))
	plantPlatformKey(t, conn, oldID, "old-anthropic-key")
	old := allSyncRows(t, conn, oldID)

	savedFrom := time.Now()
	newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", nil))
	savedTo := time.Now()

	resumed := allSyncRows(t, conn, newID)
	requireSamePosition(t, old[ScheduleAnthropicAnalyticsUsage], resumed[ScheduleAnthropicAnalyticsUsage])

	compliance := resumed[ScheduleAnthropicCompliance]
	require.WithinRange(t, compliance.PollWatermarkAt.Time, savedFrom.Add(-initialUsagePollLookback-time.Millisecond), savedTo.Add(-initialUsagePollLookback+time.Millisecond), "the never-run schedule keeps the save's reset")
	require.False(t, compliance.LastCursorID.Valid)

	costRow := resumed[ScheduleAnthropicAnalyticsCost]
	require.True(t, epochTime().Equal(costRow.PollWatermarkAt.Time), "the 31-day-old position is not resumed")
	require.False(t, costRow.PollCheckpoint.Valid)
}

func TestPausedOrDisabledOldSchedulesResumeAsActiveSchedules(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
	addAnthropicProgress(t, ctx, service.store, oldID)
	require.NoError(t, service.store.RecordSchedulePollFailure(ctx, oldID, ScheduleAnthropicCompliance, time.Now(), errors.New("placeholder refusal"), 1))
	setScheduleDisabled(t, ctx, conn, service.store, oldID, ScheduleAnthropicAnalyticsUsage, true)
	plantPlatformKey(t, conn, oldID, "old-anthropic-key")
	old := allSyncRows(t, conn, oldID)
	require.True(t, old[ScheduleAnthropicCompliance].AutoPausedAt.Valid)
	require.True(t, old[ScheduleAnthropicAnalyticsUsage].DisabledAt.Valid)

	newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", nil))

	resumed := allSyncRows(t, conn, newID)
	for _, sched := range syncSchedulesFor(ProviderAnthropicCompliance) {
		requireSamePosition(t, old[sched.schedule], resumed[sched.schedule])
		requireFreshState(t, resumed[sched.schedule])
	}
	require.Equal(t, map[string]string{
		ScheduleAnthropicCompliance:     "pending",
		ScheduleAnthropicAnalyticsUsage: "pending",
		ScheduleAnthropicAnalyticsCost:  "pending",
	}, scheduleStatuses(t, ctx, service, ProviderAnthropicCompliance))
}

func TestAScheduleRefusedAtSaveStaysPausedAtItsResumedPosition(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
	addAnthropicProgress(t, ctx, service.store, oldID)
	plantPlatformKey(t, conn, oldID, "old-anthropic-key")
	old := allSyncRows(t, conn, oldID)

	// The new key cannot read the compliance feed.
	refusing := newProviderStub(t, map[string]stubRoute{
		"/v1/compliance/activities": {status: http.StatusForbidden, body: `{"error":{"message":"compliance api not enabled"}}`},
	})
	service.credentials = newTestCredentialVerifier(t, refusing.server.URL)
	newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", nil))

	resumed := allSyncRows(t, conn, newID)
	for _, sched := range syncSchedulesFor(ProviderAnthropicCompliance) {
		requireSamePosition(t, old[sched.schedule], resumed[sched.schedule])
	}
	refused := resumed[ScheduleAnthropicCompliance]
	require.True(t, refused.AutoPausedAt.Valid, "the refused feed is still paused")
	require.Equal(t, int32(1), refused.ConsecutiveFailures)
	require.Contains(t, refused.LastPollError.String, "compliance api not enabled")
	require.Equal(t, map[string]string{
		ScheduleAnthropicCompliance:     "auto_paused",
		ScheduleAnthropicAnalyticsUsage: "pending",
		ScheduleAnthropicAnalyticsCost:  "pending",
	}, scheduleStatuses(t, ctx, service, ProviderAnthropicCompliance))
}

func TestResumingLeavesTheOldConfigAndItsKeyUnchanged(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
	addAnthropicProgress(t, ctx, service.store, oldID)
	plantPlatformKey(t, conn, oldID, "old-anthropic-key")
	oldRows := allSyncRows(t, conn, oldID)
	oldPlatform, oldOrg := storedKeyCopies(t, conn, oldID)

	newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", nil))
	require.NotEqual(t, oldID, newID)

	require.Equal(t, oldRows, allSyncRows(t, conn, oldID), "the old config's sync rows are unchanged")
	keptPlatform, keptOrg := storedKeyCopies(t, conn, oldID)
	require.Equal(t, oldPlatform, keptPlatform, "the old platform copy is kept as it was")
	require.Equal(t, oldOrg, keptOrg)
}

func TestFirstConnectAndReconnectAfterDeleteStartFreshAsBefore(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)

	savedFrom := time.Now()
	firstID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
	requireNeverSynced(t, allSyncRows(t, conn, firstID), ProviderAnthropicCompliance, savedFrom, time.Now())

	addAnthropicProgress(t, ctx, service.store, firstID)
	plantPlatformKey(t, conn, firstID, "old-anthropic-key")
	require.NoError(t, service.DeleteConfig(ctx, &gen.DeleteConfigPayload{ApikeyToken: nil, SessionToken: nil, Provider: ProviderAnthropicCompliance}))

	savedFrom = time.Now()
	reconnectedID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", conv.PtrEmpty(testExternalOrgID)))
	require.NotEqual(t, firstID, reconnectedID)
	requireNeverSynced(t, allSyncRows(t, conn, reconnectedID), ProviderAnthropicCompliance, savedFrom, time.Now())
}

// Resuming only happens while the old key can't be read. Once the new key
// is saved, changing it again starts over, which is how a refused resumed
// position is cleared.
func TestASecondKeyChangeAfterResumingStartsOverAsBefore(t *testing.T) {
	t.Parallel()

	ctx, conn, service, _, _ := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
	oldID := saveIntegration(t, ctx, service, keyPayload(ProviderCursor, "cursor-key", nil))
	watermark := time.Now().UTC().Add(-36 * time.Hour).Truncate(time.Second)
	syncID := findSyncSchedule(t, ctx, service.store, oldID, ScheduleCursor).ID
	require.NoError(t, service.store.AdvanceWatermark(ctx, syncID, timewindowpoller.PartialCheckpoint(watermark, watermark, watermark.Add(time.Hour), "3")))
	plantPlatformKey(t, conn, oldID, "old-cursor-key")

	resumedID := saveIntegration(t, ctx, service, keyPayload(ProviderCursor, "new-cursor-key", nil))
	resumed := allSyncRows(t, conn, resumedID)[ScheduleCursor]
	require.True(t, watermark.Equal(resumed.PollWatermarkAt.Time), "the first save resumes")
	require.True(t, resumed.PollCheckpoint.Valid, "the first save resumes the part-read page")

	savedFrom := time.Now()
	againID := saveIntegration(t, ctx, service, keyPayload(ProviderCursor, "newer-cursor-key", nil))
	requireStartedOver(t, allSyncRows(t, conn, againID), ProviderCursor, savedFrom, time.Now())
}

// Another admin can replace the config while this save asks the provider about
// its key. This save then replaces that newer config, which the gate never
// checked, so it starts over instead of resuming.
func TestASaveThatRacesAnotherKeyChangeStartsOverAsBefore(t *testing.T) {
	t.Parallel()

	for name, otherExternalOrgID := range map[string]string{
		"the other key is for another organization":  "org-other-placeholder",
		"the other key is for the same organization": testExternalOrgID,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, conn, service, _, orgID := newUpsertTestService(t, newProviderStub(t, nil).server.URL)
			oldID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "anthropic-key", conv.PtrEmpty(testExternalOrgID)))
			addAnthropicProgress(t, ctx, service.store, oldID)
			plantPlatformKey(t, conn, oldID, "old-anthropic-key")

			// The other save lands while this one waits on the provider.
			var racedID uuid.UUID
			var raceErr error
			var once sync.Once
			racing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				once.Do(func() {
					racedID, raceErr = saveAndPollOtherKey(ctx, conn, service.store, orgID, otherExternalOrgID)
				})
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("{}"))
			}))
			t.Cleanup(racing.Close)
			service.credentials = newTestCredentialVerifier(t, racing.URL)

			savedFrom := time.Now()
			newID := saveIntegration(t, ctx, service, keyPayload(ProviderAnthropicCompliance, "new-anthropic-key", nil))
			savedTo := time.Now()

			require.NoError(t, raceErr)
			require.NotEqual(t, uuid.Nil, racedID, "the other save ran during this one")
			require.NotEqual(t, racedID, newID)
			requireStartedOver(t, allSyncRows(t, conn, newID), ProviderAnthropicCompliance, savedFrom, savedTo)
		})
	}
}

// The copy query checks the scope itself, so a position never moves to a
// config for another external organization or org unit.
func TestCopySyncPositionsSkipsAConfigWithAnotherScope(t *testing.T) {
	t.Parallel()

	t.Run("another external organization", func(t *testing.T) {
		t.Parallel()

		ctx, conn, store, orgID := newStoreTestDB(t)
		old := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderAnthropicCompliance, "anthropic-key", true, true, conv.PtrEmpty(testExternalOrgID), nil)
		addAnthropicProgress(t, ctx, store, old.Config.ID)
		replacement := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderAnthropicCompliance, "new-anthropic-key", true, true, conv.PtrEmpty("org-other-placeholder"), nil)
		require.Equal(t, old.Config.ID, replacement.ReplacedConfigID)

		requireNothingCopied(t, ctx, conn, store, old.Config.ID, replacement.Config.ID)
	})

	t.Run("another Gemini org unit", func(t *testing.T) {
		t.Parallel()

		ctx, conn, store, orgID := newStoreTestDB(t)
		old := upsertGeminiConfigWithTx(t, ctx, conn, store, orgID, geminiTestSettings(), true)
		addGeminiProgress(t, ctx, store, old.Config.ID)
		otherUnit := ProviderSettings{DelegatedUser: "admin@example.com", OrgUnitID: "id:sales-placeholder", OrgUnitPath: "/Sales"}
		replacement := upsertGeminiConfigWithTx(t, ctx, conn, store, orgID, otherUnit, true)
		require.Equal(t, old.Config.ID, replacement.ReplacedConfigID)

		requireNothingCopied(t, ctx, conn, store, old.Config.ID, replacement.Config.ID)
	})
}

func TestUpsertWithTxReportsTheConfigANewKeyReplaced(t *testing.T) {
	t.Parallel()

	ctx, conn, store, orgID := newStoreTestDB(t)

	first := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "cursor-key", true, true, nil, nil)
	require.Equal(t, uuid.Nil, first.ReplacedConfigID, "a first connect replaces nothing")

	settings := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "", false, false, nil, nil)
	require.Equal(t, uuid.Nil, settings.ReplacedConfigID, "a settings save keeps the config")

	replaced := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "new-cursor-key", true, true, nil, nil)
	require.Equal(t, first.Config.ID, replaced.ReplacedConfigID)

	require.NoError(t, pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		return store.softDeleteWithTx(ctx, tx, orgID, ProviderCursor)
	}))
	reconnected := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "newer-cursor-key", true, true, nil, nil)
	require.Equal(t, uuid.Nil, reconnected.ReplacedConfigID, "a reconnect after delete replaces nothing")
}

// saveIntegration saves through the admin API and returns the active config.
func saveIntegration(t *testing.T, ctx context.Context, service *Service, payload *gen.UpsertConfigPayload) uuid.UUID {
	t.Helper()

	view, err := service.UpsertConfig(ctx, payload)
	require.NoError(t, err)
	require.NotNil(t, view.ID)
	id, err := uuid.Parse(*view.ID)
	require.NoError(t, err)
	return id
}

func keyPayload(provider, apiKey string, externalOrganizationID *string) *gen.UpsertConfigPayload {
	return &gen.UpsertConfigPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		Provider:               provider,
		APIKey:                 apiKey,
		Enabled:                true,
		ExternalOrganizationID: externalOrganizationID,
		BillingMode:            nil,
	}
}

// saveAndPollOtherKey saves a new Anthropic key as another admin would, then
// records one poll on the new config. It runs off the test goroutine, so it
// returns errors instead of failing the test.
func saveAndPollOtherKey(ctx context.Context, conn *pgxpool.Pool, store *Store, orgID, externalOrganizationID string) (uuid.UUID, error) {
	var result UpsertResult
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var err error
		result, err = store.upsertWithTx(ctx, tx, orgID, ProviderAnthropicCompliance, "other-anthropic-key", true, true, &externalOrganizationID, ProviderSettings{}, nil, nil, nil)
		return err
	}); err != nil {
		return uuid.Nil, fmt.Errorf("save the other key: %w", err)
	}
	schedules, err := store.ListSyncSchedules(ctx, result.Config.ID)
	if err != nil {
		return uuid.Nil, err
	}
	for _, schedule := range schedules {
		if schedule.Schedule == ScheduleAnthropicCompliance {
			watermark := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
			return result.Config.ID, store.RecordUsagePollSuccess(ctx, schedule.ID, ScheduleAnthropicCompliance, watermark, "chats:other-placeholder")
		}
	}
	return uuid.Nil, fmt.Errorf("no %s schedule on config %s", ScheduleAnthropicCompliance, result.Config.ID)
}

// requireNothingCopied runs the copy from one config to another and checks
// that it changes nothing.
func requireNothingCopied(t *testing.T, ctx context.Context, conn *pgxpool.Pool, store *Store, fromConfigID, toConfigID uuid.UUID) {
	t.Helper()

	before := allSyncRows(t, conn, toConfigID)
	var copied int64
	require.NoError(t, pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var err error
		copied, err = store.carrySyncPositionsWithTx(ctx, tx, fromConfigID, toConfigID)
		return err
	}))
	require.Zero(t, copied)
	require.Equal(t, before, allSyncRows(t, conn, toConfigID))
}

// addAnthropicProgress moves every Anthropic schedule of a config forward:
// a chat cursor on the compliance feed, a completed report window on usage,
// and a part-read report page on cost.
func addAnthropicProgress(t *testing.T, ctx context.Context, store *Store, configID uuid.UUID) {
	t.Helper()

	watermark := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	compliance := findSyncSchedule(t, ctx, store, configID, ScheduleAnthropicCompliance).ID
	require.NoError(t, store.RecordUsagePollSuccess(ctx, compliance, ScheduleAnthropicCompliance, watermark, "chats:chat-placeholder"))
	usage := findSyncSchedule(t, ctx, store, configID, ScheduleAnthropicAnalyticsUsage).ID
	require.NoError(t, store.AdvanceWatermark(ctx, usage, timewindowpoller.CompletedCheckpoint(watermark.Add(time.Hour))))
	cost := findSyncSchedule(t, ctx, store, configID, ScheduleAnthropicAnalyticsCost).ID
	require.NoError(t, store.AdvanceWatermark(ctx, cost, timewindowpoller.PartialCheckpoint(watermark, watermark, watermark.Add(24*time.Hour), "page-placeholder")))
}

// addGeminiProgress records a pending Vault export on a Gemini config.
func addGeminiProgress(t *testing.T, ctx context.Context, store *Store, configID uuid.UUID) {
	t.Helper()

	watermark := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	syncID := findSyncSchedule(t, ctx, store, configID, ScheduleGeminiCompliance).ID
	require.NoError(t, store.RecordGeminiPollSuccess(ctx, syncID, watermark, `{"export_id":"export-placeholder"}`, time.Now(), true))
}

// allSyncRows reads every sync row of a config, deleted or not, by schedule.
func allSyncRows(t *testing.T, conn *pgxpool.Pool, configID uuid.UUID) map[string]testrepo.AiIntegrationSync {
	t.Helper()

	rows, err := testrepo.New(conn).ListAIIntegrationSyncsFixture(t.Context(), configID)
	require.NoError(t, err)
	bySchedule := make(map[string]testrepo.AiIntegrationSync, len(rows))
	for _, row := range rows {
		bySchedule[row.Schedule] = row
	}
	return bySchedule
}

func scheduleStatuses(t *testing.T, ctx context.Context, service *Service, provider string) map[string]string {
	t.Helper()

	result, err := service.ListSchedules(ctx, &gen.ListSchedulesPayload{ApikeyToken: nil, SessionToken: nil, Provider: provider})
	require.NoError(t, err)
	statuses := make(map[string]string, len(result.Schedules))
	for _, schedule := range result.Schedules {
		statuses[schedule.Schedule] = schedule.Status
	}
	return statuses
}

// requireSamePosition checks that got resumes exactly where want stopped.
func requireSamePosition(t *testing.T, want, got testrepo.AiIntegrationSync) {
	t.Helper()

	require.True(t, want.PollWatermarkAt.Time.Equal(got.PollWatermarkAt.Time), "%s watermark: want %s, got %s", want.Schedule, want.PollWatermarkAt.Time, got.PollWatermarkAt.Time)
	require.Equal(t, want.PollCheckpoint, got.PollCheckpoint, "%s checkpoint", want.Schedule)
	require.Equal(t, want.LastCursorID, got.LastCursorID, "%s cursor", want.Schedule)
}

// requireFreshState checks that a schedule has no failure, success or pause
// on record and is due now.
func requireFreshState(t *testing.T, row testrepo.AiIntegrationSync) {
	t.Helper()

	require.False(t, row.LastPollError.Valid, row.Schedule)
	require.False(t, row.LastPollFailedAt.Valid, row.Schedule)
	require.False(t, row.LastPollSuccessAt.Valid, row.Schedule)
	require.Zero(t, row.ConsecutiveFailures, row.Schedule)
	require.False(t, row.AutoPausedAt.Valid, row.Schedule)
	require.False(t, row.DisabledAt.Valid, row.Schedule)
	require.False(t, row.NextPollAfter.Time.After(time.Now()), "%s is due now", row.Schedule)
}

// requireStartedOver checks the usual result of a key change: the provider's
// own schedule reaches back one lookback from the save, and the others wait at
// the never-synced epoch. savedFrom and savedTo bracket the save.
func requireStartedOver(t *testing.T, rows map[string]testrepo.AiIntegrationSync, provider string, savedFrom, savedTo time.Time) {
	t.Helper()

	lookback := initialPollLookbackForProvider(provider)
	require.Len(t, rows, len(syncSchedulesFor(provider)))
	for _, sched := range syncSchedulesFor(provider) {
		row, ok := rows[sched.schedule]
		require.True(t, ok, sched.schedule)
		require.False(t, row.PollCheckpoint.Valid, sched.schedule)
		require.False(t, row.LastCursorID.Valid, sched.schedule)
		requireFreshState(t, row)
		if sched.schedule == providerSyncSchedule(provider).schedule {
			require.WithinRange(t, row.PollWatermarkAt.Time, savedFrom.Add(-lookback-time.Millisecond), savedTo.Add(-lookback+time.Millisecond), sched.schedule)
		} else {
			require.True(t, epochTime().Equal(row.PollWatermarkAt.Time), sched.schedule)
		}
	}
}

// requireNeverSynced checks the state a first save gives: time schedules wait
// at the epoch, and cursor schedules start at the save.
func requireNeverSynced(t *testing.T, rows map[string]testrepo.AiIntegrationSync, provider string, savedFrom, savedTo time.Time) {
	t.Helper()

	require.Len(t, rows, len(syncSchedulesFor(provider)))
	for _, sched := range syncSchedulesFor(provider) {
		row, ok := rows[sched.schedule]
		require.True(t, ok, sched.schedule)
		require.False(t, row.PollCheckpoint.Valid, sched.schedule)
		require.False(t, row.LastCursorID.Valid, sched.schedule)
		requireFreshState(t, row)
		if sched.kind == SyncKindCursor {
			require.WithinRange(t, row.PollWatermarkAt.Time, savedFrom.Add(-time.Millisecond), savedTo.Add(time.Millisecond), sched.schedule)
		} else {
			require.True(t, epochTime().Equal(row.PollWatermarkAt.Time), sched.schedule)
		}
	}
}
