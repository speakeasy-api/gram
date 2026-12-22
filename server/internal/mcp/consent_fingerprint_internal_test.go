package mcp

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
)

// hosted adds a toolset-backed server to the fixture's project.
func (f *authClientFixture) hosted() uuid.UUID {
	f.t.Helper()
	toolsetID, id := uuid.New(), uuid.New()
	require.NoError(f.t, f.q.SeedToolsetFixture(f.t.Context(), authclientbackfill.SeedToolsetFixtureParams{ID: toolsetID, OrganizationID: f.orgID, ProjectID: f.projectID, Name: "Hosted " + id.String()[:8], Slug: "h-" + id.String()[:8]}))
	require.NoError(f.t, f.q.SeedHostedMCPServerFixture(f.t.Context(), authclientbackfill.SeedHostedMCPServerFixtureParams{ID: id, ProjectID: f.projectID, Slug: pgtype.Text{String: "h-" + id.String()[:8], Valid: true}, ToolsetID: validUUID(toolsetID)}))
	return id
}

// associate gives the server a live association with the fixture's registration.
func (f *authClientFixture) associate(serverID uuid.UUID) {
	f.t.Helper()
	_, err := f.q.SeedAssociationFixture(f.t.Context(), authclientbackfill.SeedAssociationFixtureParams{ProjectID: f.projectID, OrganizationID: f.orgID, McpServerID: serverID, RemoteSessionClientID: f.registration})
	require.NoError(f.t, err)
}

func TestCatalogMemberConfigurationsTypedHashIgnoresDerivedIssuer(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_consent_fingerprint_catalog")
	require.NoError(t, err)

	f := newAuthClientFixture(t, pool)
	hosted := f.hosted()
	ids := []uuid.UUID{f.serverID, hosted}
	before, err := f.service.catalogMemberConfigurations(t.Context(), f.orgID, ids)
	require.NoError(t, err)
	require.NotEmpty(t, before[f.serverID].hash)
	require.NotEmpty(t, before[f.serverID].typedHash)

	f.associate(f.serverID)
	f.associate(hosted)
	after, err := f.service.catalogMemberConfigurations(t.Context(), f.orgID, ids)
	require.NoError(t, err)

	require.NotEqual(t, before[f.serverID].hash, after[f.serverID].hash, "the full fingerprint covers the derived authorization server")
	require.Equal(t, before[f.serverID].typedHash, after[f.serverID].typedHash, "a proxied server's typed fingerprint leaves it out")
	require.NotEqual(t, before[f.serverID].hash, before[f.serverID].typedHash)

	require.NotEqual(t, before[hosted].typedHash, after[hosted].typedHash, "a hosted server is routed by its derived authorization server")
	require.Equal(t, after[hosted].hash, after[hosted].typedHash)
}

func TestConsentBackendConfigurationUsesTypedEvidence(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_consent_fingerprint_reuse")
	require.NoError(t, err)
	ctx := t.Context()

	t.Run("legacy evidence can still be computed without choosing it", func(t *testing.T) {
		t.Parallel()
		f := newAuthClientFixture(t, pool)
		endpoint := &ResolvedMcpEndpoint{OrganizationID: f.orgID, ProjectID: f.projectID, McpServerID: validUUID(f.serverID)}
		before, err := f.service.consentBackendConfiguration(ctx, endpoint)
		require.NoError(t, err)
		require.NotEqual(t, before.typedHash, before.hash)

		f.associate(f.serverID)
		after, err := f.service.consentBackendConfiguration(ctx, endpoint)
		require.NoError(t, err)
		require.Equal(t, before.typedHash, after.typedHash)
		require.NotEqual(t, before.hash, after.hash)
	})

	t.Run("typed auth clients still cover a hosted server's derived issuer", func(t *testing.T) {
		t.Parallel()
		f := newAuthClientFixture(t, pool)
		hosted := f.hosted()
		endpoint := &ResolvedMcpEndpoint{OrganizationID: f.orgID, ProjectID: f.projectID, McpServerID: validUUID(hosted)}
		before, err := f.service.consentBackendConfiguration(ctx, endpoint)
		require.NoError(t, err)
		f.associate(hosted)
		after, err := f.service.consentBackendConfiguration(ctx, endpoint)
		require.NoError(t, err)
		require.NotEqual(t, before.typedHash, after.typedHash)
	})
}

// An approval holding the typed fingerprint is compared on it, whichever gate
// the request arrived through: a gate with no member choices is judged the same.
func TestValidateCatalogMemberComparesTypedFingerprint(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_consent_fingerprint_validate")
	require.NoError(t, err)

	const (
		approvedFull  = "approved full fingerprint"
		approvedTyped = "approved typed fingerprint"
		changed       = "changed fingerprint"
	)
	for _, tc := range []struct {
		name     string
		approved connectionCatalogMember
		current  memberConfiguration
		rejected bool
	}{
		{name: "a resynchronized authorization server is ignored", approved: connectionCatalogMember{BackendHash: approvedFull, TypedBackendHash: approvedTyped}, current: memberConfiguration{hash: changed, typedHash: approvedTyped}},
		{name: "a changed configuration is detected", approved: connectionCatalogMember{BackendHash: approvedFull, TypedBackendHash: approvedTyped}, current: memberConfiguration{hash: changed, typedHash: changed}, rejected: true},
		{name: "an approval without the typed fingerprint compares the full one", approved: connectionCatalogMember{BackendHash: approvedFull}, current: memberConfiguration{hash: approvedFull, typedHash: approvedTyped}},
		{name: "an approval without the typed fingerprint detects a resync", approved: connectionCatalogMember{BackendHash: approvedFull}, current: memberConfiguration{hash: changed, typedHash: approvedTyped}, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAuthClientFixture(t, pool)
			member := metaMember{serverID: f.serverID, projectID: f.projectID, slug: "source", backend: metaMemberBackendHosted, configuration: tc.current}
			approved := tc.approved
			approved.ServerID, approved.ProjectID = member.serverID, member.projectID
			gate := &metaGateContext{
				organizationID: f.orgID, discoveryMode: metamcp.DiscoveryModeCode, execute: true,
				catalogRef: &toolfilter.CatalogReference{Mode: toolfilter.CatalogModeCached},
				catalog:    &connectionCatalog{ID: uuid.New(), Members: map[string]connectionCatalogMember{member.slug: approved}},
			}
			var logs bytes.Buffer
			f.service.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			err := f.service.validateCatalogMember(t.Context(), gate, member, catalogCheckRecorded)
			if !tc.rejected {
				require.NoError(t, err)
				return
			}
			var consent catalogConsentError
			require.ErrorAs(t, err, &consent)
			require.ErrorContains(t, err, "configuration changed")
			var diagnostic map[string]any
			require.NoError(t, json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &diagnostic))
			comparisons, ok := diagnostic[string(attr.McpConsentComparisonsKey)].(map[string]any)
			require.True(t, ok)
			require.Equal(t, tc.approved.TypedBackendHash != "", comparisons["typed_compared"])
		})
	}
}

func TestConsentInventoryFingerprintBindsTypedChoice(t *testing.T) {
	t.Parallel()
	inventory := consentToolInventory{Complete: true, Resource: "test-resource", BackendHash: "test-backend"}
	legacy := consentInventoryFingerprint(&inventory)
	require.NotEmpty(t, legacy)
	noAuth := uuid.Nil
	inventory.DirectAuthClient = &noAuth
	anonymous := consentInventoryFingerprint(&inventory)
	require.NotEqual(t, legacy, anonymous)
	id := uuid.New()
	inventory.DirectAuthClient = &id
	selected := consentInventoryFingerprint(&inventory)
	require.NotEqual(t, legacy, selected)
	require.NotEqual(t, anonymous, selected)
	id = uuid.New()
	require.NotEqual(t, selected, consentInventoryFingerprint(&inventory))
}
