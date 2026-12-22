package authclientbackfill

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// inTx runs one sync in a transaction and commits it, as a write does.
func (f *fixture) inTx(sync func(tx pgx.Tx) error) {
	f.t.Helper()
	tx := testenv.BeginTx(f.t, f.t.Context(), f.pool)
	require.NoError(f.t, sync(tx))
	require.NoError(f.t, tx.Commit(f.t.Context()))
}

// Every write that brings a server under EMA stops it offering the client an
// earlier release derived from its headers, and copies nothing onto the EMA
// client. Another server on the same source that EMA does not serve keeps it.
func TestEMASyncs_RetireDerivedHeaderClients(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"registrations", "servers", "sources"} {
		for _, shared := range []bool{false, true} {
			name := writer + "/only server on the source"
			if shared {
				name = writer + "/source shared with a server without EMA"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				usi := f.userSessionIssuer()
				source, server := f.emaSourceAt(gatewayResource, usi)
				var other uuid.UUID
				if shared {
					other = f.serverOn(source)
				}
				f.staticHeader(source, "X-Api-Key")
				f.sync(source)
				derived := SourceClientID(f.orgID, SourceKindRemote, source, TypeStaticCredential)
				require.Equal(t, []uuid.UUID{derived}, f.links(server))
				copies := f.headers(derived)

				client, issuer := f.emaClient()
				f.binding(usi, issuer, client, gatewayResource, []string{"read"})
				f.inTx(func(tx pgx.Tx) error {
					switch writer {
					case "registrations":
						return SyncEMARegistrations(t.Context(), tx, f.orgID, []uuid.UUID{client})
					case "servers":
						return SyncEMAServers(t.Context(), tx, f.orgID, []uuid.UUID{server})
					default:
						return SyncEMASources(t.Context(), tx, f.orgID, []uuid.UUID{source})
					}
				})

				ema := EMAClientID(f.orgID, issuer, client, gatewayResource)
				require.Equal(t, []uuid.UUID{ema}, f.links(server))
				require.Empty(t, f.headers(ema))
				if !shared {
					require.Empty(t, f.live(TypeStaticCredential))
					return
				}
				require.Equal(t, []uuid.UUID{derived}, f.links(other))
				require.Equal(t, []uuid.UUID{derived}, ids(f.live(TypeStaticCredential)))
				require.Equal(t, copies, f.headers(derived))
			})
		}
	}
}

// A client derived from an Authorization header is offered beside EMA until
// that header is deleted.
func TestSyncEMASources_KeepsADerivedAuthorizationClientWhileItsHeaderExists(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	source, server := f.emaSourceAt(gatewayResource, usi)
	header := f.staticHeader(source, "Authorization")
	f.sync(source)
	derived := HeaderClientID(f.orgID, SourceKindRemote, source, header, TypeStaticCredential)
	client, issuer := f.emaClient()
	f.binding(usi, issuer, client, gatewayResource, []string{"read"})
	ema := EMAClientID(f.orgID, issuer, client, gatewayResource)
	sync := func(tx pgx.Tx) error { return SyncEMASources(t.Context(), tx, f.orgID, []uuid.UUID{source}) }

	f.inTx(sync)
	require.ElementsMatch(t, []uuid.UUID{derived, ema}, f.links(server))

	require.NoError(t, f.q.SoftDeleteRemoteHeaderFixture(t.Context(), header))
	f.inTx(sync)
	require.Equal(t, []uuid.UUID{ema}, f.links(server))
	require.Empty(t, f.live(TypeStaticCredential))
}

// A server EMA reaches only through the gateways keeps the derived client for
// its direct route.
func TestSyncEMARegistrations_GatewayReachKeepsTheDerivedHeaderClient(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gatewayIssuer := f.organizationIssuer()
	f.gatewaySetting(true)
	source, server := f.emaSourceAt(gatewayResource, f.sessionIssuer())
	f.staticHeader(source, "X-Api-Key")
	f.sync(source)
	derived := SourceClientID(f.orgID, SourceKindRemote, source, TypeStaticCredential)
	client, issuer := f.emaClient()
	f.binding(gatewayIssuer, issuer, client, gatewayResource, []string{})

	f.inTx(func(tx pgx.Tx) error {
		return SyncEMARegistrations(t.Context(), tx, f.orgID, []uuid.UUID{client})
	})
	ema := EMAClientID(f.orgID, issuer, client, gatewayResource)
	require.ElementsMatch(t, []uuid.UUID{derived, ema}, f.links(server))
}

// Setting up EMA leaves an administrator's own header credential, and a
// derived one an administrator offers on another server.
func TestSyncEMARegistrations_KeepsAdministratorHeaderClients(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	source, server := f.emaSourceAt(gatewayResource, usi)
	f.staticHeader(source, "X-Api-Key")
	f.sync(source)
	derived := SourceClientID(f.orgID, SourceKindRemote, source, TypeStaticCredential)
	explicit := f.adminHeaderClient(server)
	elsewhere := f.serverOn(f.source())
	require.NoError(t, f.q.SeedServerAuthClientLinkFixture(t.Context(), SeedServerAuthClientLinkFixtureParams{ProjectID: f.projectID, OrganizationID: f.orgID, McpServerID: elsewhere, AuthClientID: derived, Source: "admin"}))
	client, issuer := f.emaClient()
	f.binding(usi, issuer, client, gatewayResource, []string{"read"})

	f.inTx(func(tx pgx.Tx) error {
		return SyncEMARegistrations(t.Context(), tx, f.orgID, []uuid.UUID{client})
	})
	ema := EMAClientID(f.orgID, issuer, client, gatewayResource)
	offered, err := f.q.ListServerAuthClientsFixture(t.Context(), server)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{explicit, ema}, offered)
	require.ElementsMatch(t, []uuid.UUID{explicit, derived}, ids(f.live(TypeStaticCredential)))
}

// A server that matches an EMA setup but gets no EMA client from it keeps the
// derived client, which may be the only one its callers can use.
func TestSyncEMARegistrations_KeepsTheDerivedClientWhereEMADoesNotServe(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"metadata refuses the issuer", "conflicting setups"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			usi := f.userSessionIssuer()
			source, server := f.emaSourceAt(gatewayResource, usi)
			f.staticHeader(source, "X-Api-Key")
			f.sync(source)
			derived := SourceClientID(f.orgID, SourceKindRemote, source, TypeStaticCredential)
			client, issuer := f.emaClient()
			f.binding(usi, issuer, client, gatewayResource, []string{"read"})
			if reason == "conflicting setups" {
				f.binding(f.userSessionIssuer(), issuer, client, gatewayResource, []string{"write"})
			} else {
				f.validProtectedResource(gatewayResource, "https://mcp.vendor.example.com/.well-known/oauth-protected-resource/mcp", []string{"https://other-issuer.example.com"})
			}

			f.inTx(func(tx pgx.Tx) error {
				return SyncEMARegistrations(t.Context(), tx, f.orgID, []uuid.UUID{client})
			})
			require.Empty(t, f.live(TypeEMA))
			require.Equal(t, []uuid.UUID{derived}, f.links(server))
			require.Equal(t, []uuid.UUID{derived}, ids(f.live(TypeStaticCredential)))
		})
	}
}
