package plugins_test

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	mcpmetarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func rotateObservabilityPayload(fate string) *gen.RotateObservabilityCredentialPayload {
	return &gen.RotateObservabilityCredentialPayload{
		PreviousKeyFate:  fate,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	}
}

// listHooksKeys returns the project's live (unexpired) observability hooks keys,
// newest first -- the set a rotation retires.
func listHooksKeys(t *testing.T, ctx context.Context, conn *pgxpool.Pool) []keysrepo.ApiKey {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	all, err := keysrepo.New(conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)

	var keys []keysrepo.ApiKey
	for _, key := range all {
		if !key.ProjectID.Valid || key.ProjectID.UUID != *authCtx.ProjectID {
			continue
		}
		if !strings.HasPrefix(key.Name, "plugins-hooks-") {
			continue
		}
		if key.ExpiresAt.Valid && !key.ExpiresAt.Time.After(time.Now()) {
			continue
		}
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b keysrepo.ApiKey) int {
		return b.CreatedAt.Time.Compare(a.CreatedAt.Time)
	})

	return keys
}

// keyExpiry reads the grace deadline a rotation wrote for one key.
func keyExpiry(t *testing.T, ctx context.Context, conn *pgxpool.Pool, keyHash string) time.Time {
	t.Helper()

	key, err := keysrepo.New(conn).GetAPIKeyByKeyHash(ctx, keyHash)
	require.NoError(t, err)
	require.True(t, key.ExpiresAt.Valid, "expected a grace deadline")

	return key.ExpiresAt.Time
}

func setKeyExpiry(t *testing.T, ctx context.Context, conn *pgxpool.Pool, keyHash string, expiresAt time.Time) {
	t.Helper()

	require.NoError(t, testrepo.New(conn).SetAPIKeyExpiresAtFixture(ctx, testrepo.SetAPIKeyExpiresAtFixtureParams{
		ExpiresAt: conv.ToPGTimestamptz(expiresAt),
		KeyHash:   keyHash,
	}))
}

func TestRotateObservabilityCredential_RevokeImmediately(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)

	before := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, before, 1)

	createBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
	require.NoError(t, err)
	revokeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
	require.NoError(t, err)
	require.NotEmpty(t, result.Key)
	require.True(t, strings.HasPrefix(result.Key, result.KeyPrefix))
	require.Equal(t, "revoke_immediately", result.PreviousKeyFate)
	require.Len(t, result.PreviousKeys, 1)
	require.Equal(t, before[0].ID.String(), result.PreviousKeys[0].ID)
	require.Nil(t, result.PreviousKeysExpireAt)
	require.False(t, result.MarketplaceRepublished)
	require.NotNil(t, result.MarketplaceUpdateDeferred)
	require.False(t, *result.MarketplaceUpdateDeferred)

	after := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, after, 1)
	require.Equal(t, result.KeyPrefix, after[0].KeyPrefix)
	require.NotEqual(t, before[0].ID, after[0].ID)

	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, before[0].KeyHash)
	require.ErrorIs(t, err, pgx.ErrNoRows, "the revoked key must stop authenticating")

	createAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
	require.NoError(t, err)
	revokeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Equal(t, createBefore+1, createAfter)
	require.Equal(t, revokeBefore+1, revokeAfter)
}

func TestRotateObservabilityCredential_GraceExpiresPreviousKeys(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)

	before := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, before, 1)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.Equal(t, "grace", result.PreviousKeyFate)
	require.Len(t, result.PreviousKeys, 1)
	require.NotNil(t, result.PreviousKeysExpireAt)
	expiresAt, err := time.Parse(time.RFC3339, *result.PreviousKeysExpireAt)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().UTC().Add(7*24*time.Hour), expiresAt, time.Minute)

	// A scoped key carrying an expiry must keep authenticating until that expiry;
	// this is the whole point of the grace window.
	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, before[0].KeyHash)
	require.NoError(t, err, "the previous key must stay valid during the grace window")

	setKeyExpiry(t, ctx, ti.conn, before[0].KeyHash, time.Now().UTC().Add(-time.Second))

	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, before[0].KeyHash)
	require.ErrorIs(t, err, pgx.ErrNoRows, "the key must stop authenticating once the grace window closes")
}

func TestRotateObservabilityCredential_GraceDoesNotReviveExpiredKeys(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)

	keys := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, keys, 1)
	expired := keys[0]
	setKeyExpiry(t, ctx, ti.conn, expired.KeyHash, time.Now().UTC().Add(-time.Hour))

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.Empty(t, result.PreviousKeys, "an already-expired key is not a previous key to retire")
	require.Nil(t, result.PreviousKeysExpireAt)

	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, expired.KeyHash)
	require.ErrorIs(t, err, pgx.ErrNoRows, "a grace rotation must not hand an expired key a new window")
}

func TestRotateObservabilityCredential_ConcurrentRotationsRetireOriginalKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)

	original := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, original, 1)

	type rotation struct {
		result *gen.RotateObservabilityCredentialResult
		err    error
	}
	results := make(chan rotation, 2)
	for range 2 {
		go func() {
			result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
			results <- rotation{result: result, err: err}
		}()
	}

	minted := make([]string, 0, 2)
	for range 2 {
		got := <-results
		require.NoError(t, got.err)
		require.NotEmpty(t, got.result.Key)
		minted = append(minted, got.result.Key)
	}

	// Each rotation retires only the keys that predate its own cutoff, so it can
	// never revoke a replacement minted after that cutoff. Two rotations that
	// genuinely overlap therefore both survive; two that serialize end with the
	// later one winning, which is ordinary last-writer-wins. What must never
	// happen is the pair cancelling out and leaving the project with no usable
	// hooks credential.
	surviving := 0
	for _, key := range minted {
		hash, err := auth.GetAPIKeyHash(key)
		require.NoError(t, err)
		if _, err := keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, hash); err == nil {
			surviving++
		}
	}
	require.NotZero(t, surviving, "overlapping rotations must not revoke every replacement")

	// The credential that existed before either rotation must be gone.
	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, original[0].KeyHash)
	require.ErrorIs(t, err, pgx.ErrNoRows, "overlapping rotations must not leave the pre-rotation key valid")

	require.Len(t, listHooksKeys(t, ctx, ti.conn), surviving)
}

func TestRotateObservabilityCredential_GraceDoesNotExtendAnOpenWindow(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)

	original := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, original, 1)

	first, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.NotNil(t, first.PreviousKeysExpireAt)
	firstDeadline, err := time.Parse(time.RFC3339, *first.PreviousKeysExpireAt)
	require.NoError(t, err)

	// Rotating again must not push the original key's deadline further out;
	// otherwise repeated rotations keep one credential alive indefinitely.
	second, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.NotEmpty(t, second.PreviousKeys)

	deadline := keyExpiry(t, ctx, ti.conn, original[0].KeyHash)
	require.WithinDuration(t, firstDeadline, deadline, time.Second,
		"the original key must keep the deadline its first grace rotation set")
}

func TestRotateObservabilityCredential_RejectsDisabledObservability(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	disabled := false
	_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName:      nil,
		ObservabilityEnabled: &disabled,
		SessionToken:         nil,
		ProjectSlugInput:     nil,
	})
	require.NoError(t, err)

	_, err = ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "Turn on the observability plugin")

	require.Empty(t, listHooksKeys(t, ctx, ti.conn), "a rejected rotation must not mint a credential")
}

func TestRotateObservabilityCredential_RefusesWhenPublishedMCPCannotBeCarried(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	publishTestObservabilityProject(t, ctx, ti, "rotate-uncarriable")

	keysBefore, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	mcpCountBefore := countPluginMCPKeys(keysBefore)

	// The published repo can no longer be read, so the MCP component cannot be
	// carried. Regenerating it would mint a replacement consumer key and rewrite
	// the packages customers installed, so the rotation must refuse instead.
	mock.lastPushedFiles = nil

	_, err = ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeFailedPrecondition, oopsErr.Code)

	keysAfter, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	require.Equal(t, mcpCountBefore, countPluginMCPKeys(keysAfter), "a refused rotation must not mint a consumer key")
}

func TestRotateObservabilityCredential_ForbiddenWithoutOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	ctx = authz.GrantsToContext(ctx, nil)

	_, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestRotateObservabilityCredential_InvalidFate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("never"))
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestRotateObservabilityCredential_NoPreviousKeys(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
	require.NoError(t, err)
	require.Empty(t, result.PreviousKeys)
	require.NotEmpty(t, result.Key)
	require.NotEmpty(t, result.KeyPrefix)
}

func TestRotateObservabilityCredential_DoesNotTouchConsumerKeys(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	publishTestObservabilityProject(t, ctx, ti, "rotate-consumer")

	keysBefore, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	var mcpKeyID string
	for _, key := range keysBefore {
		if strings.HasPrefix(key.Name, "plugins-mcp-") {
			mcpKeyID = key.ID.String()
		}
	}
	require.NotEmpty(t, mcpKeyID)
	mcpCountBefore := countPluginMCPKeys(keysBefore)

	_, err = ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
	require.NoError(t, err)

	keysAfter, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	var mcpStillPresent bool
	for _, key := range keysAfter {
		if key.ID.String() == mcpKeyID {
			mcpStillPresent = true
		}
	}
	require.True(t, mcpStillPresent, "consumer MCP keys must survive observability rotation")
	require.Equal(t, mcpCountBefore, countPluginMCPKeys(keysAfter), "rotation must not mint a replacement consumer MCP key")
}

func TestRotateObservabilityCredential_RepublishesMarketplaceWhenEligible(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	publishTestObservabilityProject(t, ctx, ti, "rotate-publish")

	claudeObservability, _ := orgObservabilitySlugs(t, ctx, ti)
	hooksBefore := publishedHooksAPIKey(t, mock, claudeObservability)
	require.NotEmpty(t, hooksBefore)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.True(t, result.MarketplaceRepublished)
	require.NotNil(t, result.MarketplaceUpdateDeferred)
	require.False(t, *result.MarketplaceUpdateDeferred)
	require.Contains(t, result.Key, result.KeyPrefix)

	hooksAfter := publishedHooksAPIKey(t, mock, claudeObservability)
	require.Equal(t, result.Key, hooksAfter, "the republished plugin must embed the returned credential")
	require.NotEqual(t, hooksBefore, hooksAfter)
}

func TestRotateObservabilityCredential_DefersMarketplaceWhenGated(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	publishTestObservabilityProject(t, ctx, ti, "rotate-gated")

	claudeObservability, _ := orgObservabilitySlugs(t, ctx, ti)
	hooksBefore := publishedHooksAPIKey(t, mock, claudeObservability)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.False(t, result.MarketplaceRepublished)
	require.NotNil(t, result.MarketplaceUpdateDeferred)
	require.True(t, *result.MarketplaceUpdateDeferred, "a published marketplace that kept the old credential must be reported")
	require.NotEqual(t, hooksBefore, result.Key)

	require.Equal(t, hooksBefore, publishedHooksAPIKey(t, mock, claudeObservability),
		"a gated org's marketplace must keep the previous credential")
}

// A hooks-only rotation carries the MCP component, so an MCP change made since
// the last publish must still be pending afterwards -- recording the live
// fingerprints would let the next publish skip that change.
func TestRotateObservabilityCredential_KeepsPendingMCPChangePending(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "rotate-pending"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "rotate-pending-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("rotate-pending server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	distributeTestSkill(t, ctx, ti, plugin.ID, "rotate-pending-skill")

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	// Change the plugin set without republishing.
	secondToolset := createTestToolset(t, ctx, ti.conn, "rotate-pending-toolset-2")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(secondToolset.ID.String()),
		DisplayName: conv.PtrEmpty("rotate-pending second server"),
		Policy:      "required",
		SortOrder:   1,
	})
	require.NoError(t, err)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.True(t, result.MarketplaceRepublished)

	status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.NotNil(t, status.UpToDate)
	require.False(t, *status.UpToDate, "the MCP change made before the rotation must still be pending")
}

// flakyRolloutProvider clears the hooks rollout for the first N payload reads
// and withholds it afterwards, which is what a flag flip between the handler's
// eligibility check and publishProject's re-read looks like.
type flakyRolloutProvider struct {
	mu               sync.Mutex
	clearedResponses int
	payload          []byte
	cleared          int
	withheld         int
}

// reads reports how many payload reads have been answered cleared and uncleared,
// so a test can prove which reads a call actually made rather than only what it
// concluded.
func (p *flakyRolloutProvider) reads() (cleared, withheld int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.cleared, p.withheld
}

// clearNext clears the rollout for the next n payload reads and withholds it
// after that, so a test can say exactly which read sees clearance.
func (p *flakyRolloutProvider) clearNext(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.clearedResponses = n
}

func (p *flakyRolloutProvider) FlagPayload(_ context.Context, _ feature.Flag, _ string, _ map[string]string) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.clearedResponses <= 0 {
		p.withheld++

		return nil, nil
	}
	p.clearedResponses--
	p.cleared++

	return p.payload, nil
}

func (p *flakyRolloutProvider) IsFlagEnabled(_ context.Context, _ feature.Flag, _ string, _ map[string]string) (bool, error) {
	return false, nil
}

func (p *flakyRolloutProvider) IsFlagEnabledLocal(_ context.Context, _ feature.Flag, _ string, _, _ map[string]string) (bool, error) {
	return false, nil
}

// A rotation the publish path declines after this handler's own gate check must
// still persist the credential it already handed back, or retiring the previous
// keys would leave the project with nothing that authenticates.
func TestRotateObservabilityCredential_PersistsKeyWhenPublishDeclines(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &flakyRolloutProvider{payload: []byte(`{"version": 9999}`), clearedResponses: 0, mu: sync.Mutex{}, cleared: 0, withheld: 0}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)

	features.clearNext(math.MaxInt)
	publishTestObservabilityProject(t, ctx, ti, "rotate-declined")

	// Rewind the published hooks version so the org now has an upgrade pending:
	// the gate holds an uncleared org at its published version, which is what
	// makes publishProject decline a rotation.
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	rewindPublishedHooksVersion(t, ctx, ti.conn, *authCtx.ProjectID, "0")

	// Exactly one more cleared read: the rotation handler's own eligibility
	// check. publishProject's re-read then comes back uncleared, which is what a
	// flag flip between the two reads looks like.
	features.clearNext(1)

	claudeObservability, _ := orgObservabilitySlugs(t, ctx, ti)
	publishedBefore := publishedHooksAPIKey(t, mock, claudeObservability)

	clearedBefore, withheldBefore := features.reads()

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
	require.NoError(t, err)

	// Pin the interleaving this test exists for: the handler's own check has to be
	// the cleared read, and publishProject has to re-read the gate and be refused.
	// If a later change moves the cleared read elsewhere, the handler takes the
	// ordinary deferral branch instead — where every assertion below still holds —
	// so assert the reads, not only their consequences.
	clearedAfter, withheldAfter := features.reads()
	require.Equal(t, clearedBefore+1, clearedAfter, "the rotation handler's eligibility check must be the cleared read")
	require.Greater(t, withheldAfter, withheldBefore, "publishProject must re-read the gate and be refused")

	require.False(t, result.MarketplaceRepublished)
	require.NotNil(t, result.MarketplaceUpdateDeferred)
	require.True(t, *result.MarketplaceUpdateDeferred)

	// The marketplace keeps the previous credential, as the gate demands.
	require.Equal(t, publishedBefore, publishedHooksAPIKey(t, mock, claudeObservability))

	// The key handed to the caller must authenticate even though it never
	// reached the marketplace.
	hash, err := auth.GetAPIKeyHash(result.Key)
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, hash)
	require.NoError(t, err, "a declined publish must still persist the credential it returned")

	live := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, live, 1)
	require.Equal(t, result.KeyPrefix, live[0].KeyPrefix)
}

// A rotation the gate declines must publish nothing at all. Falling through to
// an ordinary publish would do work the caller never asked for: regenerating the
// MCP component mints a replacement consumer key, and regenerating an
// uncarriable hooks subtree mints a third hooks key while advancing a gated org
// past the gate that just held it back.
func TestRotateObservabilityCredential_DeclinedRotationPublishesNothing(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &flakyRolloutProvider{payload: []byte(`{"version": 9999}`), clearedResponses: 0, mu: sync.Mutex{}, cleared: 0, withheld: 0}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	features.clearNext(math.MaxInt)
	publishTestObservabilityProject(t, ctx, ti, "rotate-gated-pending")

	// An MCP change the project has not published yet: without the early return
	// this is what carries a declined rotation into a full publish.
	secondToolset := createTestToolset(t, ctx, ti.conn, "rotate-gated-pending-toolset-2")
	plugins, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{SessionToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.NotEmpty(t, plugins.Plugins)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugins.Plugins[0].ID,
		ToolsetID:   conv.PtrEmpty(secondToolset.ID.String()),
		DisplayName: conv.PtrEmpty("rotate-gated-pending second server"),
		Policy:      "required",
		SortOrder:   1,
	})
	require.NoError(t, err)

	rewindPublishedHooksVersion(t, ctx, ti.conn, *authCtx.ProjectID, "0")

	keysBefore, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	mcpCountBefore := countPluginMCPKeys(keysBefore)

	claudeObservability, _ := orgObservabilitySlugs(t, ctx, ti)
	publishedBefore := publishedHooksAPIKey(t, mock, claudeObservability)

	// Cleared for the handler's own check, withheld for publishProject's re-read.
	features.clearNext(1)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
	require.NoError(t, err)
	require.False(t, result.MarketplaceRepublished)
	require.NotNil(t, result.MarketplaceUpdateDeferred)
	require.True(t, *result.MarketplaceUpdateDeferred)

	keysAfter, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	require.Equal(t, mcpCountBefore, countPluginMCPKeys(keysAfter),
		"a declined rotation must not mint a replacement consumer key")

	require.Equal(t, publishedBefore, publishedHooksAPIKey(t, mock, claudeObservability),
		"a declined rotation must leave the published credential alone")

	// Exactly one new hooks key: the one handed to the caller, persisted locally.
	live := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, live, 1)
	require.Equal(t, result.KeyPrefix, live[0].KeyPrefix)

	hash, err := auth.GetAPIKeyHash(result.Key)
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, hash)
	require.NoError(t, err)
}

// publishTestObservabilityProject gives the project a plugin, a skill, and a
// published marketplace, which is the state a credential rotation acts on.
func publishTestObservabilityProject(t *testing.T, ctx context.Context, ti *testInstance, name string) {
	t.Helper()

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: name})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, name+"-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty(name + " server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	distributeTestSkill(t, ctx, ti, plugin.ID, name+"-skill")

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
}

func publishedHooksAPIKey(t *testing.T, mock *mockGitHubPublisher, observabilitySlug string) string {
	t.Helper()

	raw, ok := mock.lastPushedFiles[observabilitySlug+"/speakeasy.json"]
	require.True(t, ok, "published marketplace must contain the observability plugin config")

	var config struct {
		HooksAPIKey string `json:"hooks_api_key"`
	}
	require.NoError(t, json.Unmarshal(raw, &config))

	return config.HooksAPIKey
}

func countPluginMCPKeys(keys []keysrepo.ApiKey) int {
	count := 0
	for _, key := range keys {
		if strings.HasPrefix(key.Name, "plugins-mcp-") {
			count++
		}
	}

	return count
}

// failNextHooksKeyRetirement makes the next UPDATE of a hooks key raise, which
// is what a retirement failure looks like from inside the rotation: the
// replacement has been inserted, the previous keys have not been retired yet.
func failNextHooksKeyRetirement(t *testing.T, ctx context.Context, conn *pgxpool.Pool) {
	t.Helper()

	// A trigger is the only way to make one specific statement fail mid
	// transaction; there is no query to generate for it.
	//nolint:glint // notestingrawsql: fault injection needs DDL, which sqlc cannot express.
	_, err := conn.Exec(ctx, `
CREATE OR REPLACE FUNCTION test_fail_hooks_retirement() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'injected retirement failure';
END
$$;
CREATE TRIGGER test_fail_hooks_retirement
BEFORE UPDATE ON api_keys
FOR EACH ROW WHEN (OLD.name LIKE 'plugins-hooks-%')
EXECUTE FUNCTION test_fail_hooks_retirement();`)
	require.NoError(t, err)
}

// A rotation that has not published anything must be all-or-nothing: a failure
// while retiring the previous keys cannot leave the replacement behind, or the
// project ends up with an extra live credential nobody asked for and the caller
// is told the rotation failed.
func TestRotateObservabilityCredential_RetirementFailureLeavesNoExtraKey(t *testing.T) {
	t.Parallel()

	for _, fate := range []string{"revoke_immediately", "grace"} {
		t.Run(fate, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestPluginsService(t)

			_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
			require.NoError(t, err)

			before := listHooksKeys(t, ctx, ti.conn)
			require.Len(t, before, 1)

			failNextHooksKeyRetirement(t, ctx, ti.conn)

			_, err = ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload(fate))
			require.Error(t, err)

			after := listHooksKeys(t, ctx, ti.conn)
			require.Len(t, after, len(before),
				"a failed rotation must not leave an extra active key")
			require.Equal(t, before[0].ID, after[0].ID,
				"the surviving key must be the one that was already there")
		})
	}
}

// The response reports the deadline the database settled on, not the one this
// rotation asked for: a key already inside a shorter window keeps its earlier
// expiry, so promising seven more days would be false.
func TestRotateObservabilityCredential_DoesNotOverpromiseGraceDeadline(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)

	original := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, original, 1)

	shortWindow := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	setKeyExpiry(t, ctx, ti.conn, original[0].KeyHash, shortWindow)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.Len(t, result.PreviousKeys, 1)

	actual := keyExpiry(t, ctx, ti.conn, original[0].KeyHash)
	require.WithinDuration(t, shortWindow, actual, time.Second,
		"the key must keep its earlier deadline")

	require.NotNil(t, result.PreviousKeys[0].ExpiresAt)
	perKey, err := time.Parse(time.RFC3339, *result.PreviousKeys[0].ExpiresAt)
	require.NoError(t, err)
	require.WithinDuration(t, actual, perKey, time.Second,
		"each key must report the deadline it actually has")

	require.NotNil(t, result.PreviousKeysExpireAt)
	reported, err := time.Parse(time.RFC3339, *result.PreviousKeysExpireAt)
	require.NoError(t, err)
	require.False(t, reported.After(actual),
		"the rotation must not promise validity beyond an existing key's expiry")
}

// Once the replacement is on GitHub there is no rolling it back, so a failure
// while retiring the previous keys must not fail the request: the one-time
// plaintext of a credential that is already live and published would be lost.
// The rotation reports itself incomplete instead, and a retry finishes the job.
func TestRotateObservabilityCredential_PublishedRotationReportsUnretiredKeys(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	publishTestObservabilityProject(t, ctx, ti, "rotate-partial")

	claudeObservability, _ := orgObservabilitySlugs(t, ctx, ti)
	hooksBefore := publishedHooksAPIKey(t, mock, claudeObservability)
	require.NotEmpty(t, hooksBefore)

	failNextHooksKeyRetirement(t, ctx, ti.conn)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err, "a published rotation must not fail once the key is out the door")
	require.NotEmpty(t, result.Key)
	require.True(t, result.MarketplaceRepublished)
	require.False(t, result.PreviousKeysRetired, "the caller must be told the previous keys are still live")
	require.Empty(t, result.PreviousKeys)
	require.Nil(t, result.PreviousKeysExpireAt)

	require.Equal(t, result.Key, publishedHooksAPIKey(t, mock, claudeObservability),
		"the published plugin must embed the returned credential")
}

// A leaked credential stays replaceable while the marketplace repository waits
// for staff to bind it: the rotation completes in the database and reports the
// marketplace update as deferred.
func TestRotateObservabilityCredential_DefersMarketplaceWhenRepositoryUnbound(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	publishTestObservabilityProject(t, ctx, ti, "rotate-unbound")
	_, err := ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate a legacy connection with no binding.
		"DELETE FROM plugin_repository_bindings WHERE project_id = $1", *authCtx.ProjectID)
	require.NoError(t, err)
	before := listHooksKeys(t, ctx, ti.conn)
	require.NotEmpty(t, before)
	mock.pushFilesCalled = false

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("revoke_immediately"))
	require.NoError(t, err)
	require.False(t, result.MarketplaceRepublished)
	require.NotNil(t, result.MarketplaceUpdateDeferred)
	require.True(t, *result.MarketplaceUpdateDeferred)
	require.True(t, result.PreviousKeysRetired)
	require.Len(t, result.PreviousKeys, len(before))
	require.False(t, mock.pushFilesCalled)

	for _, key := range before {
		_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, key.KeyHash)
		require.ErrorIs(t, err, pgx.ErrNoRows, "the revoked key must stop authenticating")
	}
	after := listHooksKeys(t, ctx, ti.conn)
	require.Len(t, after, 1)
	require.Equal(t, result.KeyPrefix, after[0].KeyPrefix)
}

func TestRotateObservabilityCredential_CarriedMCPReadmeMatchesPublishedCredential(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Rotate Env"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "rotate-env-toolset")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)

	mcpRepo := mcpmetarepo.New(ti.conn)
	metadata, err := mcpRepo.UpsertMetadataByMcpServerID(ctx, mcpmetarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID:               toolset.ID,
		ProjectID:                 *authCtx.ProjectID,
		ExternalDocumentationUrl:  pgtype.Text{Valid: false},
		ExternalDocumentationText: pgtype.Text{Valid: false},
		LogoID:                    uuid.NullUUID{Valid: false},
		Instructions:              pgtype.Text{Valid: false},
		DefaultEnvironmentID:      uuid.NullUUID{Valid: false},
		InstallationOverrideUrl:   pgtype.Text{Valid: false},
	})
	require.NoError(t, err)
	_, err = mcpRepo.UpsertEnvironmentConfig(ctx, mcpmetarepo.UpsertEnvironmentConfigParams{
		ProjectID:         *authCtx.ProjectID,
		McpMetadataID:     metadata.ID,
		VariableName:      "PUBLISHED_API_KEY",
		HeaderDisplayName: pgtype.Text{String: "Authorization", Valid: true},
		ProvidedBy:        "user",
	})
	require.NoError(t, err)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Rotate Public"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	serverInfo := plugins.PluginServerInfo{ID: toolset.ID.String(), Slug: toolset.Slug}
	publishedAlias, err := plugins.PluginEnvVarName(serverInfo, "PUBLISHED_API_KEY")
	require.NoError(t, err)
	draftAlias, err := plugins.PluginEnvVarName(serverInfo, "DRAFT_API_KEY")
	require.NoError(t, err)

	// Change the live credential name without republishing.
	require.NoError(t, mcpRepo.DeleteAllEnvironmentConfigs(ctx, metadata.ID))
	_, err = mcpRepo.UpsertEnvironmentConfig(ctx, mcpmetarepo.UpsertEnvironmentConfigParams{
		ProjectID:         *authCtx.ProjectID,
		McpMetadataID:     metadata.ID,
		VariableName:      "DRAFT_API_KEY",
		HeaderDisplayName: pgtype.Text{String: "Authorization", Valid: true},
		ProvidedBy:        "user",
	})
	require.NoError(t, err)

	result, err := ti.service.RotateObservabilityCredential(ctx, rotateObservabilityPayload("grace"))
	require.NoError(t, err)
	require.True(t, result.MarketplaceRepublished)

	codexMCP := string(mock.lastPushedFiles[plugin.Slug+"-codex/.mcp.json"])
	require.Contains(t, codexMCP, publishedAlias)
	require.NotContains(t, codexMCP, draftAlias)

	readme := string(mock.lastPushedFiles["README.md"])
	require.Contains(t, readme, publishedAlias)
	require.NotContains(t, readme, draftAlias)
}
