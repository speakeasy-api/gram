package remotemcp_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	mcpregistryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestServerViewOffersCatalogueUpgrade(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	old := f.insert(t, ctx, "https://mcp.example.test/move/v1", "1.0.0")
	current := f.insert(t, ctx, "https://mcp.example.test/move/v2", "2.0.0")
	unrecorded := f.insert(t, ctx, "https://mcp.example.test/move/v1", "")
	otherTransport := f.insertWith(t, ctx, "sse", "https://mcp.example.test/move/v1", "1.0.0")
	edited := f.insert(t, ctx, "https://elsewhere.example.test/mcp", "1.0.0")

	get := func(id string) *gen.GetServerPayload { return &gen.GetServerPayload{ID: &id} }

	view, err := f.ti.service.GetServer(ctx, get(old.String()))
	require.NoError(t, err)
	require.Equal(t, "1.0.0", *view.CatalogueVersion)
	require.Equal(t, moveEntry, *view.CatalogueEntry)
	require.NotNil(t, view.Upgrade)
	require.Equal(t, "2.0.0", view.Upgrade.Version)
	require.True(t, view.Upgrade.SelfServe)
	require.Equal(t, "https://mcp.example.test/move/v2", *view.Upgrade.URL)
	require.True(t, view.Upgrade.ReconnectRequired, "the URL changes, so sign-ins bound to the old one stop routing")
	require.Nil(t, view.Upgrade.Reason)

	view, err = f.ti.service.GetServer(ctx, get(current.String()))
	require.NoError(t, err)
	require.Nil(t, view.Upgrade, "a server on the default version has no upgrade")

	view, err = f.ti.service.GetServer(ctx, get(unrecorded.String()))
	require.NoError(t, err)
	require.Nil(t, view.CatalogueVersion)
	require.Nil(t, view.CatalogueEntry)
	require.Nil(t, view.Upgrade, "an unrecorded server goes through the staff path")

	view, err = f.ti.service.GetServer(ctx, get(otherTransport.String()))
	require.NoError(t, err)
	require.NotNil(t, view.Upgrade)
	require.False(t, view.Upgrade.SelfServe)
	require.Nil(t, view.Upgrade.URL)
	require.Contains(t, *view.Upgrade.Reason, "reinstall")
	require.Nil(t, view.CatalogueEntry, "the recorded version doesn't list the URL for this transport")

	view, err = f.ti.service.GetServer(ctx, get(edited.String()))
	require.NoError(t, err)
	require.Equal(t, "1.0.0", *view.CatalogueVersion)
	require.Nil(t, view.CatalogueEntry, "an edited URL no longer serves the recorded entry, so guided setup falls back to the URL")
}

func TestServerViewHidesReinstallWhileEntryIsUnavailable(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	entries := moveCatalogue(t)
	for i := range entries {
		if entries[i].Name == moveEntry {
			entries[i].Secrets = []mcpregistry.SecretSlot{{Key: "oauth_client", Description: "x", Required: true, Kind: mcpregistry.SecretKindOAuthClient, Issuer: "move-vendor"}}
		}
	}
	f.ti.service.SetCatalogue(entries)
	inPlace := f.insert(t, ctx, "https://mcp.example.test/move/v1", "1.0.0")
	reinstall := f.insertWith(t, ctx, "sse", "https://mcp.example.test/move/v1", "1.0.0")
	get := func(id string) *gen.GetServerPayload { return &gen.GetServerPayload{ID: &id} }

	// The entry is hidden and installs are refused, so reinstall guidance
	// would point nowhere. An in-place upgrade keeps the existing install.
	view, err := f.ti.service.GetServer(ctx, get(reinstall.String()))
	require.NoError(t, err)
	require.Nil(t, view.Upgrade)
	view, err = f.ti.service.GetServer(ctx, get(inPlace.String()))
	require.NoError(t, err)
	require.NotNil(t, view.Upgrade)
	require.True(t, view.Upgrade.SelfServe)

	registry := mcpregistryrepo.New(f.ti.conn)
	issuer, err := registry.InsertGlobalIssuerFixture(ctx, mcpregistryrepo.InsertGlobalIssuerFixtureParams{Slug: "move-vendor", Issuer: "https://move-vendor.example.test"})
	require.NoError(t, err)
	require.NoError(t, registry.InsertGlobalIssuerClientFixture(ctx, mcpregistryrepo.InsertGlobalIssuerClientFixtureParams{RemoteSessionIssuerID: issuer, Deleted: false, TokenEndpointAuthMethod: pgtype.Text{String: "", Valid: false}, ClientSecretEncrypted: pgtype.Text{String: "", Valid: false}}))
	view, err = f.ti.service.GetServer(ctx, get(reinstall.String()))
	require.NoError(t, err)
	require.NotNil(t, view.Upgrade)
	require.False(t, view.Upgrade.SelfServe)
}

func TestUpgradeServer(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	old := f.insert(t, ctx, "https://mcp.example.test/move/v1", "1.0.0")
	otherTransport := f.insertWith(t, ctx, "sse", "https://mcp.example.test/move/v1", "1.0.0")

	_, err := f.ti.service.UpgradeServer(ctx, &gen.UpgradeServerPayload{ID: old.String(), ToVersion: "3.0.0"})
	requireOopsCode(t, err, oops.CodeConflict)
	require.Equal(t, "https://mcp.example.test/move/v1", f.get(t, ctx, old).Url, "a refused upgrade changes nothing")

	view, err := f.ti.service.UpgradeServer(ctx, &gen.UpgradeServerPayload{ID: old.String(), ToVersion: "2.0.0"})
	require.NoError(t, err)
	require.Equal(t, "https://mcp.example.test/move/v2", view.URL)
	require.Equal(t, "2.0.0", *view.CatalogueVersion)
	require.Equal(t, moveEntry, *view.CatalogueEntry, "the entry stays the same across a URL change")
	require.Nil(t, view.Upgrade)
	row := f.get(t, ctx, old)
	require.Equal(t, moveEntry, row.RegistrySpecifier.String)
	require.Equal(t, "2.0.0", row.RegistryVersion.String)

	_, err = f.ti.service.UpgradeServer(ctx, &gen.UpgradeServerPayload{ID: old.String(), ToVersion: "2.0.0"})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = f.ti.service.UpgradeServer(ctx, &gen.UpgradeServerPayload{ID: otherTransport.String(), ToVersion: "2.0.0"})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.Equal(t, "https://mcp.example.test/move/v1", f.get(t, ctx, otherTransport).Url)
}
