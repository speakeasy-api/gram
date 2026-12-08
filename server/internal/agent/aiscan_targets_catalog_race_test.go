package agent_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	seedrepo "github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// A staff catalog edit the cached snapshot has not caught up with still
// decides what an organization's own target may claim: the write waits for
// the edit's lock, then reads the catalog tables.
func TestUpsertAiScanTargetWaitsForAndHonoursAnUncommittedCatalogEdit(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))

	const url = "https://race.example.test/oauth/client.json"
	tx, err := ti.conn.Begin(ctx) //nolint:glint // notestingrawsql: the catalog write lock held across this transaction is the behavior under test.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, adminrepo.New(tx).AdminLockAICatalog(ctx))
	require.NoError(t, testrepo.New(tx).InsertDocumentFixture(ctx, testrepo.InsertDocumentFixtureParams{
		ID: uuid.New(), AiProductID: "claude-code", Url: url, DisplayName: "Race", Enabled: true, IsPattern: false,
	}))

	payload := chatgptDesktopPayload()
	payload.GatewayClient = &gen.AiScanTargetGatewayClient{CimdVendorKeys: nil, OauthClientIds: []string{url}, ClientInfoNames: nil}
	done := make(chan error, 1)
	go func() {
		_, err := ti.service.UpsertAiScanTarget(ctx, payload)
		done <- err
	}()

	select {
	case err := <-done:
		require.FailNow(t, "the organization write did not wait for the catalog edit", "%v", err)
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, tx.Commit(ctx))

	err = <-done
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "both claim the OAuth client id")
}

// An organization one below the device cap cannot add a tool once staff have
// added a default, even before its cached catalog has caught up.
func TestUpsertAiScanTargetCountsADefaultTheCachedCatalogMisses(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))
	seeded, err := aivendors.Load(ctx, ti.conn, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	ti.service.SetAICatalog(aivendors.NewStore(seeded))

	for i := range aitargets.MaxTargets - 1 - len(aitargets.Defaults(seeded)) {
		target := aitargets.ZeroTarget()
		target.ID = fmt.Sprintf("own-%03d", i)
		target.DisplayName = "Own"
		target.Category = aitargets.CategoryHarness
		target.Signatures.Binaries = []string{"own"}
		_, err := repo.New(ti.conn).UpsertAIScanTarget(ctx, aitargets.UpsertParams(ti.orgID, target))
		require.NoError(t, err)
	}

	n, err := seedrepo.New(ti.conn).InsertProduct(ctx, seedrepo.InsertProductParams{
		ID: "staff-added-tool", VendorKey: "staff-added", DisplayName: "Staff Added", Category: conv.ToPGText("harness"),
		BundleIds: []string{}, Binaries: []string{"staff-added"}, ConfigDirs: []string{}, ProcessNames: []string{},
		VersionPlistKey: conv.ToPGTextEmpty(""), ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)

	_, err = ti.service.UpsertAiScanTarget(ctx, chatgptDesktopPayload())
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the maximum of %d", aitargets.MaxTargets))
}

// A default deferred from the device list still owns its gateway matchers, so
// an edit cannot claim them while it waits for room.
func TestUpsertAiScanTargetCannotClaimADeferredDefaultsMatcher(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))

	const url = "https://deferred.example.test/oauth/client.json"
	admin := adminrepo.New(ti.conn)
	stock, err := admin.AdminGetAIProduct(ctx, aitargets.OpenWhisprID)
	require.NoError(t, err)
	n, err := admin.AdminUpdateAIProduct(ctx, adminrepo.AdminUpdateAIProductParams{
		DisplayName: stock.DisplayName, Category: conv.ToPGText(string(aitargets.CategoryHarness)),
		BundleIds: stock.BundleIds, Binaries: stock.Binaries, ConfigDirs: stock.ConfigDirs, ProcessNames: stock.ProcessNames,
		VersionPlistKey: stock.VersionPlistKey, ClientInfoNames: stock.ClientInfoNames,
		Actor: "test", ID: stock.ID, Revision: stock.UpdatedAt,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	require.NoError(t, testrepo.New(ti.conn).InsertDocumentFixture(ctx, testrepo.InsertDocumentFixtureParams{
		ID: uuid.New(), AiProductID: aitargets.OpenWhisprID, Url: url, DisplayName: "Deferred", Enabled: true, IsPattern: false,
	}))
	catalog, err := aivendors.Load(ctx, ti.conn, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	builtin, ok := aitargets.DefaultByID(catalog, aitargets.OpenWhisprID)
	require.True(t, ok)
	require.Equal(t, []string{url}, builtin.GatewayClient.OAuthClientIDs)
	ti.service.SetAICatalog(aivendors.NewStore(catalog))

	// One past the cap, so OpenWhispr is deferred.
	for i := range aitargets.MaxTargets + 1 - len(aitargets.Defaults(catalog)) {
		target := aitargets.ZeroTarget()
		target.ID = fmt.Sprintf("own-%03d", i)
		target.DisplayName = "Own"
		target.Category = aitargets.CategoryHarness
		target.Signatures.Binaries = []string{"own"}
		_, err := repo.New(ti.conn).UpsertAIScanTarget(ctx, aitargets.UpsertParams(ti.orgID, target))
		require.NoError(t, err)
	}
	list, err := aitargets.LoadOrganizationList(ctx, repo.New(ti.conn), ti.orgID, catalog)
	require.NoError(t, err)
	_, served := list.Snapshot.ByID(aitargets.OpenWhisprID)
	require.False(t, served)

	edit := chatgptDesktopPayload()
	edit.ID = "own-000"
	edit.GatewayClient = &gen.AiScanTargetGatewayClient{CimdVendorKeys: nil, OauthClientIds: []string{url}, ClientInfoNames: nil}
	_, err = ti.service.UpsertAiScanTarget(ctx, edit)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "both claim the OAuth client id")

	edit.GatewayClient = nil
	_, err = ti.service.UpsertAiScanTarget(ctx, edit)
	require.NoError(t, err, "an edit that claims nothing of the deferred default still saves")
}

// A vendor key staff retire after an organization claimed it stays on the
// saved target and blocks no other write, but cannot be newly claimed.
func TestUpsertAiScanTargetKeepsAVendorKeyStaffRetired(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))

	n, err := seedrepo.New(ti.conn).InsertProduct(ctx, seedrepo.InsertProductParams{
		ID: "retired-signin", VendorKey: "retired-vendor", DisplayName: "Retired", Category: conv.ToPGTextEmpty(""),
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{},
		VersionPlistKey: conv.ToPGTextEmpty(""), ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	doc := uuid.New()
	require.NoError(t, testrepo.New(ti.conn).InsertDocumentFixture(ctx, testrepo.InsertDocumentFixtureParams{
		ID: doc, AiProductID: "retired-signin", Url: "https://retired.example.test/client.json", DisplayName: "Retired", Enabled: true, IsPattern: false,
	}))

	claimant := chatgptDesktopPayload()
	claimant.GatewayClient = &gen.AiScanTargetGatewayClient{CimdVendorKeys: []string{"retired-vendor"}, OauthClientIds: nil, ClientInfoNames: nil}
	_, err = ti.service.UpsertAiScanTarget(ctx, claimant)
	require.NoError(t, err)

	_, err = adminrepo.New(ti.conn).AdminSetAIProductDocumentEnabled(ctx, adminrepo.AdminSetAIProductDocumentEnabledParams{Enabled: false, Actor: "test", ID: doc})
	require.NoError(t, err)

	unrelated := chatgptDesktopPayload()
	unrelated.ID = "unrelated-tool"
	_, err = ti.service.UpsertAiScanTarget(ctx, unrelated)
	require.NoError(t, err, "an unrelated save is not held to the retired claim")

	renamed := chatgptDesktopPayload()
	renamed.DisplayName = "Renamed"
	renamed.GatewayClient = nil
	result, err := ti.service.UpsertAiScanTarget(ctx, renamed)
	require.NoError(t, err, "an edit keeping the saved claim still saves")
	require.Equal(t, []string{"retired-vendor"}, result.Target.GatewayClient.CimdVendorKeys)

	unrelated.GatewayClient = &gen.AiScanTargetGatewayClient{CimdVendorKeys: []string{"retired-vendor"}, OauthClientIds: nil, ClientInfoNames: nil}
	_, err = ti.service.UpsertAiScanTarget(ctx, unrelated)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "does not name a single CIMD-publishing vendor")
}
