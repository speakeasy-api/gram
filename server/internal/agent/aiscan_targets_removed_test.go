package agent_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	agentclient "github.com/speakeasy-api/gram/server/gen/http/agent/client"
	agentserver "github.com/speakeasy-api/gram/server/gen/http/agent/server"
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

func TestListAiScanTargetsShowsABlockOnARemovedProductButAgentsNeverGetIt(t *testing.T) {
	t.Parallel()
	// A row written before products were linked has no product id.
	for name, link := range map[string]pgtype.Text{"linked": conv.ToPGText("zed"), "unlinked": {String: "", Valid: false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestAgentService(t)
			ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
			require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))
			_, err := repo.New(ti.conn).SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
				OrganizationID: ti.orgID, ID: "zed", AiProductID: link, Status: "blocked", Rationale: conv.ToPGTextEmpty(""),
			})
			require.NoError(t, err)
			require.NoError(t, testrepo.New(ti.conn).EditProductFixture(ctx, testrepo.EditProductFixtureParams{
				ID: "zed", DisplayName: "Zed", DeletedAt: pgtype.Timestamptz{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true, InfinityModifier: pgtype.Finite},
			}))
			snapshot, err := aivendors.Load(ctx, ti.conn, testenv.NewLogger(t), aitargets.ValidateCatalog)
			require.NoError(t, err)
			ti.service.SetAICatalog(aivendors.NewStore(snapshot))

			listed, err := ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{})
			require.NoError(t, err)
			var zed *gen.AiScanTarget
			for _, target := range listed.Targets {
				if target.ID == "zed" {
					zed = target
				}
			}
			require.NotNil(t, zed, "the admin can see the block that still applies")
			require.Equal(t, "Zed", zed.DisplayName)
			require.Equal(t, "blocked", zed.Access.State)
			require.Equal(t, "removed", conv.PtrValOr(zed.Access.CatalogStatus, ""))

			poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
			require.NoError(t, err)
			require.NotContains(t, servedTargetIDs(t, aiScanEnvelope(t, poll)), "zed", "device agents never probe for a removed product")

			custom := chatgptDesktopPayload()
			custom.ID = "zed"
			_, err = ti.service.UpsertAiScanTarget(ctx, custom)
			requireAiScanErrorCode(t, err, oops.CodeConflict, "a custom target must not replace the retained block")
			row, err := repo.New(ti.conn).GetAIScanTargetForUpdate(ctx, repo.GetAIScanTargetForUpdateParams{OrganizationID: ti.orgID, ID: "zed"})
			require.NoError(t, err)
			require.Equal(t, "blocked", row.Status)
			require.Equal(t, link, row.AiProductID)
			poll, err = ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
			require.NoError(t, err)
			require.NotContains(t, servedTargetIDs(t, aiScanEnvelope(t, poll)), "zed")
		})
	}
}

func TestListAiScanTargetsKeepsARemovedProductWithNoCategory(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))
	_, err := seedrepo.New(ti.conn).InsertProduct(ctx, seedrepo.InsertProductParams{
		ID: "gone-tool", VendorKey: "gone", DisplayName: "Gone Tool", Category: pgtype.Text{},
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(ti.conn).InsertDocumentFixture(ctx, testrepo.InsertDocumentFixtureParams{
		ID: uuid.New(), AiProductID: "gone-tool", Url: "https://gone.example.com/client.json", DisplayName: "Gone Tool", Enabled: true, IsPattern: false,
	}))
	_, err = repo.New(ti.conn).SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
		OrganizationID: ti.orgID, ID: "gone-tool", AiProductID: conv.ToPGText("gone-tool"), Status: "blocked", Rationale: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(ti.conn).EditProductFixture(ctx, testrepo.EditProductFixtureParams{
		ID: "gone-tool", DisplayName: "Gone Tool", DeletedAt: pgtype.Timestamptz{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true, InfinityModifier: pgtype.Finite},
	}))
	snapshot, err := aivendors.Load(ctx, ti.conn, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	ti.service.SetAICatalog(aivendors.NewStore(snapshot))

	listed, err := ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{})
	require.NoError(t, err)
	var gone *gen.AiScanTarget
	for _, target := range listed.Targets {
		if target.ID == "gone-tool" {
			gone = target
		}
	}
	require.NotNil(t, gone, "a block that applies always has a row to clear")
	require.Equal(t, "other", gone.Category, "a product with no category is sent as other")
	require.Equal(t, "blocked", gone.Access.State)

	// The generated Go client validates response enums, so one row must not reject the list.
	response := httptest.NewRecorder()
	require.NoError(t, agentserver.EncodeListAiScanTargetsResponse(goahttp.ResponseEncoder)(ctx, response, listed))
	result := response.Result()
	defer func() { _ = result.Body.Close() }()
	_, err = agentclient.DecodeListAiScanTargetsResponse(goahttp.ResponseDecoder, false)(result) //nolint:bodyclose // result.Body is closed by the defer above.
	require.NoError(t, err)
}

func TestUpsertAiScanTargetKeepsADormantDecisionOnALiveProduct(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))
	_, err := seedrepo.New(ti.conn).InsertProduct(ctx, seedrepo.InsertProductParams{
		ID: "quiet-tool", VendorKey: "quiet", DisplayName: "Quiet Tool", Category: pgtype.Text{},
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	_, err = repo.New(ti.conn).SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
		OrganizationID: ti.orgID, ID: "quiet-tool", AiProductID: conv.ToPGText("quiet-tool"), Status: "blocked", Rationale: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)
	snapshot, err := aivendors.Load(ctx, ti.conn, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	ti.service.SetAICatalog(aivendors.NewStore(snapshot))

	listed, err := ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{})
	require.NoError(t, err)
	for _, target := range listed.Targets {
		require.NotEqual(t, "quiet-tool", target.ID, "a live product with no document is not listed")
	}

	custom := chatgptDesktopPayload()
	custom.ID = "quiet-tool"
	_, err = ti.service.UpsertAiScanTarget(ctx, custom)
	requireAiScanErrorCode(t, err, oops.CodeConflict)
	row, err := repo.New(ti.conn).GetAIScanTargetForUpdate(ctx, repo.GetAIScanTargetForUpdateParams{OrganizationID: ti.orgID, ID: "quiet-tool"})
	require.NoError(t, err)
	require.Equal(t, "blocked", row.Status)
	require.Equal(t, "quiet-tool", row.AiProductID.String)
}
