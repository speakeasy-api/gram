package mcp

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	authclientsrepo "github.com/speakeasy-api/gram/server/internal/authclients/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestConfiguredAuthOfferPersonalRegistrations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		clientType string
		personal   bool
	}{
		{authz.AuthClientTypeRemoteSession, true},
		{authz.AuthClientTypeEMA, true},
		{authz.AuthClientTypeServiceAccount, false},
		{authz.AuthClientTypeStaticCredential, false},
		{authz.AuthClientTypePassThrough, false},
	} {
		t.Run(tc.clientType, func(t *testing.T) {
			t.Parallel()
			registration := uuid.New()
			offer := configuredAuthOffer{clients: []upstreamclientsrepo.ListServerConsentAuthClientsRow{{
				AuthClientID:          uuid.NullUUID{UUID: uuid.New(), Valid: true},
				ClientType:            pgtype.Text{String: tc.clientType, Valid: true},
				RemoteSessionClientID: uuid.NullUUID{UUID: registration, Valid: true},
			}}}
			if tc.personal {
				require.Equal(t, []uuid.UUID{registration}, offer.personalRegistrations())
			} else {
				require.Empty(t, offer.personalRegistrations(), "shared credentials must never become personal consent cards")
			}
		})
	}
}

// Discovery must agree with what execution serves for the same offered client.
func TestGatewayOfferCapabilityFollowsServingResolver(t *testing.T) {
	t.Parallel()
	type row = upstreamclientsrepo.GetAuthClientSelectionRow
	same := func(*row) {}
	for _, tc := range []struct {
		name       string
		clientType string
		edit       func(*row)
		tunneled   bool
		headers    []proxy.ConfiguredHeader
		source     []proxy.ConfiguredHeader
		supported  bool
	}{
		{name: "personal independent of legacy association", clientType: authClientTypeRemoteSession, edit: same, supported: true},
		{name: "shared", clientType: authClientTypeServiceAccount, edit: same, supported: true},
		{name: "static", clientType: authClientTypeStaticCredential, edit: same, supported: true},
		{name: "unknown type", clientType: "unknown", edit: same},
		{name: "disabled client", clientType: authClientTypeRemoteSession, edit: func(r *row) { r.ClientEnabled.Bool = false }},
		{name: "deleted registration", clientType: authClientTypeRemoteSession, edit: func(r *row) { r.RegistrationLive = false }},
		{name: "detached registration", clientType: authClientTypeRemoteSession, edit: func(r *row) { r.RegistrationAttached = false }},
		{name: "server credential header", clientType: authClientTypeRemoteSession, edit: func(r *row) { r.ServerHasCredentialHeaders = true }, supported: true},
		{name: "identity provider", clientType: authClientTypeEMA, edit: same, supported: true},
		{name: "chaining", clientType: authClientTypeRemoteSession, edit: func(r *row) { r.RegistrationHasEma = true }, supported: true},
		{name: "derived OAuth", clientType: authClientTypeServiceAccount, edit: func(r *row) { r.HeadersDerived = true }, supported: true},
		{name: "derived static", clientType: authClientTypeStaticCredential, edit: func(r *row) { r.HeadersDerived, r.ServerHasCredentialHeaders = true, true }, supported: true},
		{name: "derived static with no server headers left", clientType: authClientTypeStaticCredential, edit: func(r *row) { r.HeadersDerived = true }},
		{name: "server requires a caller header", clientType: authClientTypeRemoteSession, edit: same, source: []proxy.ConfiguredHeader{{Name: "X-Key", ValueFromRequestHeader: "X-Key", IsRequired: true}}},
		{name: "required caller header", clientType: authClientTypeRemoteSession, edit: same, headers: []proxy.ConfiguredHeader{{Name: "X-Key", ValueFromRequestHeader: "X-Key", IsRequired: true}}},
		{name: "OAuth replaces authorization", clientType: authClientTypeRemoteSession, edit: same, headers: []proxy.ConfiguredHeader{{Name: "Authorization", ValueFromRequestHeader: "Authorization", IsRequired: true}}, supported: true},
		{name: "static auxiliary header", clientType: authClientTypeRemoteSession, edit: same, headers: []proxy.ConfiguredHeader{{Name: "X-Key", StaticValue: "configured", IsRequired: true}}, supported: true},
		{name: "tunneled personal", clientType: authClientTypeRemoteSession, edit: same, tunneled: true, supported: true},
		{name: "tunneled personal with a deleted registration", clientType: authClientTypeRemoteSession, edit: func(r *row) { r.RegistrationLive = false }, tunneled: true},
		{name: "tunneled static requires upstream auth", clientType: authClientTypeStaticCredential, edit: same, tunneled: true},
		{name: "tunneled static needs no upstream auth", clientType: authClientTypeStaticCredential, edit: func(r *row) { r.RequiresUpstreamAuth = false }, tunneled: true, supported: true},
		{name: "tunneled static pending setup", clientType: authClientTypeStaticCredential, edit: func(r *row) { r.RequiresUpstreamAuth = false; r.UpstreamAuthPending = true }, tunneled: true},
		{name: "identity provider with a deleted registration", clientType: authClientTypeEMA, edit: func(r *row) { r.RegistrationLive = false }},
		{name: "tunneled identity provider", clientType: authClientTypeEMA, edit: same, tunneled: true, supported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			serverID, clientID, registration := uuid.New(), uuid.New(), uuid.New()
			selection := row{
				McpServerID:          serverID,
				AuthClientID:         validUUID(clientID),
				ClientID:             validUUID(clientID),
				ClientType:           pgtype.Text{String: tc.clientType, Valid: true},
				ClientEnabled:        pgtype.Bool{Bool: true, Valid: true},
				ClientDeleted:        pgtype.Bool{Bool: false, Valid: true},
				RegistrationID:       validUUID(registration),
				RegistrationLive:     true,
				RegistrationAttached: true,
				Associated:           true,
				RequiresUpstreamAuth: true,
				Tunneled:             tc.tunneled,
			}
			if isHeadersOnlyType(tc.clientType) {
				selection.RegistrationID = uuid.NullUUID{}
			}
			tc.edit(&selection)
			member := metaMember{serverID: serverID, remoteServerID: validUUID(uuid.New())}
			if tc.tunneled {
				member = metaMember{serverID: serverID, tunneledServerID: validUUID(uuid.New())}
			}
			offer := configuredAuthOffer{clients: []upstreamclientsrepo.ListServerConsentAuthClientsRow{{
				AuthClientID: validUUID(clientID),
				ClientType:   pgtype.Text{String: tc.clientType, Valid: true},
			}}}
			metadata := gatewayOfferMetadata{
				headers:    map[uuid.UUID][]proxy.ConfiguredHeader{clientID: tc.headers},
				source:     map[uuid.UUID][]proxy.ConfiguredHeader{member.remoteServerID.UUID: tc.source},
				selections: map[[2]uuid.UUID]upstreamclientsrepo.GetAuthClientSelectionRow{{serverID, clientID}: selection},
			}
			require.Equal(t, tc.supported, gatewayOfferCapability(member, offer, metadata))
		})
	}
}

func TestGatewayOfferCapabilityRequiresPinnedRegistration(t *testing.T) {
	t.Parallel()
	server, pinned, sibling, pinnedAuth, siblingAuth := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	kind := pgtype.Text{String: authClientTypeRemoteSession, Valid: true}
	member := metaMember{serverID: server, tunneledServerID: validUUID(uuid.New())}
	offer := configuredAuthOffer{clients: []upstreamclientsrepo.ListServerConsentAuthClientsRow{
		{AuthClientID: validUUID(pinnedAuth), ClientType: kind, RemoteSessionClientID: validUUID(pinned)},
		{AuthClientID: validUUID(siblingAuth), ClientType: kind, RemoteSessionClientID: validUUID(sibling)},
	}}
	capable := upstreamclientsrepo.GetAuthClientSelectionRow{
		AuthClientID: validUUID(siblingAuth), ClientID: validUUID(siblingAuth), ClientType: kind,
		ClientEnabled: pgtype.Bool{Bool: true, Valid: true}, ClientDeleted: pgtype.Bool{Valid: true},
		RegistrationID: validUUID(sibling), RegistrationLive: true, RegistrationAttached: true,
		Associated: true, RequiresUpstreamAuth: true, Tunneled: true,
	}
	metadata := gatewayOfferMetadata{selections: map[[2]uuid.UUID]upstreamclientsrepo.GetAuthClientSelectionRow{{server, siblingAuth}: capable}}
	require.True(t, gatewayOfferCapability(member, offer, metadata), "ordinary discovery can use the capable sibling")
	require.False(t, gatewayOfferCapability(member, offer.forPersonalRegistration(pinned), metadata), "a sibling cannot authorize the pinned grant")
	require.True(t, gatewayOfferCapability(member, offer.forPersonalRegistration(sibling), metadata))
}

func TestGatewayOfferCapabilityDropsDeletedRegistration(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_gateway_offer_registration_gone")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	f.oauthClient(authClientTypeRemoteSession)
	member := metaMember{serverID: f.serverID, remoteServerID: validUUID(f.remoteID)}
	capability := func() bool {
		offers, err := f.service.configuredAuthOffers(t.Context(), f.orgID, []uuid.UUID{f.serverID})
		require.NoError(t, err)
		require.Len(t, offers[f.serverID].clients, 1)
		metadata, err := f.service.loadGatewayOfferMetadata(t.Context(), f.orgID, []metaMember{member}, offers)
		require.NoError(t, err)
		return gatewayOfferCapability(member, offers[f.serverID], metadata)
	}
	require.True(t, capability())
	require.NoError(t, f.q.SoftDeleteRemoteSessionClientFixture(t.Context(), f.registration))
	require.False(t, capability(), "execution refuses a client whose registration is gone")
}

func TestGatewayOfferCapabilityTunneledHeaderClient(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_gateway_offer_tunneled")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	f.tunneled()
	id := f.adminClient(authClientTypeStaticCredential, uuid.NullUUID{})
	offers, err := f.service.configuredAuthOffers(t.Context(), f.orgID, []uuid.UUID{f.serverID})
	require.NoError(t, err)
	member := metaMember{serverID: f.serverID, tunneledServerID: validUUID(uuid.New())}
	metadata, err := f.service.loadGatewayOfferMetadata(t.Context(), f.orgID, []metaMember{member}, offers)
	require.NoError(t, err)
	require.Contains(t, metadata.selections, [2]uuid.UUID{f.serverID, id})
	require.False(t, gatewayOfferCapability(member, offers[f.serverID], metadata), "a tunnel cannot send the headers required for outbound authentication")
}

func TestConfiguredAuthOffersMissingIsNotNoAuth(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_configured_auth_offers")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	missing := uuid.New()
	offers, err := f.service.configuredAuthOffers(t.Context(), f.orgID, []uuid.UUID{f.serverID, missing})
	require.NoError(t, err)
	require.Contains(t, offers, f.serverID)
	require.NotContains(t, offers, missing)
	otherTenant, err := f.service.configuredAuthOffers(t.Context(), "org_other", []uuid.UUID{f.serverID})
	require.NoError(t, err)
	require.Empty(t, otherTenant)
	choices, err := f.service.consentAuthChoices(t.Context(), f.orgID, urn.NewUserSubject("user_1"), []consentAuthServer{{id: missing, projectID: f.projectID}, {id: f.serverID, projectID: f.projectID}}, nil, nil, false)
	require.NoError(t, err)
	require.Equal(t, consentAuthSetupIncomplete, choices[missing].Status)
	require.Equal(t, consentAuthNoAuth, choices[f.serverID].Status)
}

func TestConfiguredAuthOffersDoNotDecryptOrVetoAdminHeaders(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_gateway_offer_metadata")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	f.requireSourceHeader(f.sourceHeader("X-API-Key", true, pgtype.Text{}, text("X-API-Key")))
	id := f.adminClient(authClientTypeStaticCredential, uuid.NullUUID{})
	f.copyHeader(id, "X-API-Key", true, true, text("not-valid-ciphertext"), pgtype.Text{})
	// Discovery must work without decrypting stored secrets.
	f.service.enc = nil
	offers, err := f.service.configuredAuthOffers(t.Context(), f.orgID, []uuid.UUID{f.serverID})
	require.NoError(t, err)
	headers, err := f.service.gatewayAuthHeaderMetadata(t.Context(), f.orgID, []uuid.UUID{id})
	require.NoError(t, err)
	require.Equal(t, "configured", headers[id][0].StaticValue)
	require.True(t, headers[id][0].IsSecret)
	member := metaMember{serverID: f.serverID, remoteServerID: validUUID(f.remoteID)}
	metadata, err := f.service.loadGatewayOfferMetadata(t.Context(), f.orgID, []metaMember{member}, offers)
	require.NoError(t, err)
	supported := gatewayOfferCapability(member, offers[f.serverID], metadata)
	require.True(t, supported, "the client's own value replaces the source's header of the same name")
	require.True(t, metadata.source[f.remoteID][0].IsSecret)
}

func TestConfiguredAuthOffersDerivedClientUsesTheServersHeaders(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_gateway_offer_backfill")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	f.requireSourceHeader(f.sourceHeader("X-API-Key", true, pgtype.Text{}, text("X-API-Key")))
	id := f.client(authClientTypeStaticCredential, uuid.NullUUID{}, true)
	f.copyHeader(id, "X-API-Key", true, true, text("old-static-value"), pgtype.Text{})
	offers, err := f.service.configuredAuthOffers(t.Context(), f.orgID, []uuid.UUID{f.serverID})
	require.NoError(t, err)
	headers, err := f.service.gatewayAuthHeaderMetadata(t.Context(), f.orgID, []uuid.UUID{id})
	require.NoError(t, err)
	require.NotEmpty(t, headers)
	member := metaMember{serverID: f.serverID, remoteServerID: validUUID(f.remoteID)}
	metadata, err := f.service.loadGatewayOfferMetadata(t.Context(), f.orgID, []metaMember{member}, offers)
	require.NoError(t, err)
	supported := gatewayOfferCapability(member, offers[f.serverID], metadata)
	require.False(t, supported, "a derived client sends the server's headers, one of which only the caller can supply")
}

func TestGatewayOfferMetadataBatchesMembersAndClients(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_gateway_offer_batch")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	var members []metaMember
	var ids []uuid.UUID
	for range 3 {
		f.serverID, f.remoteID = f.server()
		f.requireSourceHeader(f.sourceHeader("X-API-Key", true, pgtype.Text{}, text("X-API-Key")))
		admin := f.adminClient(authClientTypeStaticCredential, uuid.NullUUID{})
		f.copyHeader(admin, "X-API-Key", true, true, text("not-ciphertext"), pgtype.Text{})
		stale := f.client(authClientTypeStaticCredential, uuid.NullUUID{}, true)
		f.copyHeader(stale, "X-API-Key", true, true, text("old-copy"), pgtype.Text{})
		members = append(members, metaMember{serverID: f.serverID, remoteServerID: validUUID(f.remoteID)})
		ids = append(ids, f.serverID)
	}
	offers, err := f.service.configuredAuthOffers(t.Context(), f.orgID, ids)
	require.NoError(t, err)
	tracer := &gatewayMetadataQueryCounter{}
	config := pool.Config()
	config.ConnConfig.Tracer = tracer
	countedPool, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	defer countedPool.Close()
	f.service.db = countedPool
	f.service.enc = nil
	metadata, err := f.service.loadGatewayOfferMetadata(t.Context(), f.orgID, members, offers)
	require.NoError(t, err)
	require.EqualValues(t, 3, tracer.queries.Load(), "header and selection reads are constant, not per member or client")
	require.Len(t, metadata.selections, 6)
	for _, member := range members {
		require.True(t, gatewayOfferCapability(member, offers[member.serverID], metadata))
		for _, client := range offers[member.serverID].clients {
			single, err := upstreamclientsrepo.New(pool).GetAuthClientSelection(t.Context(), upstreamclientsrepo.GetAuthClientSelectionParams{
				// Discovery must agree with the serving resolver, which
				// reads typed state.
				Proposed: true, ProposedAuthClientID: client.AuthClientID, McpServerIds: []uuid.UUID{member.serverID}, OrganizationID: f.orgID, TypedOnly: true,
			})
			require.NoError(t, err)
			require.Len(t, single, 1)
			require.Equal(t, single[0], metadata.selections[[2]uuid.UUID{member.serverID, client.AuthClientID.UUID}], "batch must preserve the serving resolver's decision inputs")
		}
	}
	other, err := f.service.loadGatewayOfferMetadata(t.Context(), "org_other", members, offers)
	require.NoError(t, err)
	require.Empty(t, other.source)
	require.Empty(t, other.headers)
	require.Empty(t, other.selections)
}

type gatewayMetadataQueryCounter struct{ queries atomic.Int64 }

func (q *gatewayMetadataQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	q.queries.Add(1)
	return ctx
}

func (*gatewayMetadataQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestGatewayOfferMetadataDetachedClientRetainsSourceRequirements(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_gateway_offer_detached")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	f.requireSourceHeader(f.sourceHeader("X-API-Key", true, pgtype.Text{}, text("X-API-Key")))
	// A stored secret must not be decrypted, even after the last link is removed.
	f.requireSourceHeader(f.sourceHeader("X-Other-Key", true, text("not-ciphertext"), pgtype.Text{}))
	id := f.adminClient(authClientTypeStaticCredential, uuid.NullUUID{})
	_, err = authclientsrepo.New(pool).DetachAuthClientFromServer(t.Context(), authclientsrepo.DetachAuthClientFromServerParams{OrganizationID: f.orgID, McpServerID: f.serverID, AuthClientID: id})
	require.NoError(t, err)
	offers, err := f.service.configuredAuthOffers(t.Context(), f.orgID, []uuid.UUID{f.serverID})
	require.NoError(t, err)
	require.Empty(t, offers[f.serverID].clients)
	require.False(t, offers[f.serverID].pending, "a historical link suppresses pending despite remaining source headers")
	f.service.enc = nil
	member := metaMember{serverID: f.serverID, remoteServerID: validUUID(f.remoteID)}
	metadata, err := f.service.loadGatewayOfferMetadata(t.Context(), f.orgID, []metaMember{member}, offers)
	require.NoError(t, err)
	require.Len(t, metadata.source[f.remoteID], 2)
	supported, _ := remoteMemberAuth(metadata.source[f.remoteID], false)
	require.False(t, supported, "detached clients do not erase required caller headers")
}
