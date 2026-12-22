package remotemcp_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
)

// createSourceAndServer provisions a remote source with an MCP server in front
// of it, the pairing the dashboard creates.
func createSourceAndServer(t *testing.T, ctx context.Context, ti *testInstance) *gen.CreateServerAndMcpServerResult {
	t.Helper()

	result, err := ti.service.CreateServerAndMcpServer(ctx, &gen.CreateServerAndMcpServerPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		Name:                new("Remote source"),
		URL:                 "https://mcp.example.com",
		TransportType:       "streamable-http",
		UserSessionIssuerID: nil,
	})
	require.NoError(t, err)

	return result
}

// setHeader saves a header on a source, stored or forwarded from the caller.
func setHeader(t *testing.T, ctx context.Context, ti *testInstance, sourceID, name string, forwarded bool) string {
	t.Helper()

	header, err := ti.service.CreateServerHeader(ctx, newCreateServerHeaderPayload(sourceID, name, func(p *gen.CreateServerHeaderPayload) {
		if forwarded {
			p.ValueFromRequestHeader = new("X-Caller-Key")
			return
		}
		p.Value, p.IsSecret = new("first-secret"), new(true)
	}))
	require.NoError(t, err)

	return header.ID
}

// changeHeader edits a stored header and then deletes it, calling check after
// each write.
func changeHeader(t *testing.T, ctx context.Context, ti *testInstance, headerID, name string, check func()) {
	t.Helper()

	_, err := ti.service.UpdateServerHeader(ctx, newUpdateServerHeaderPayload(headerID, name, func(p *gen.UpdateServerHeaderPayload) {
		p.Value, p.IsSecret = new("rotated-secret"), new(true)
	}))
	require.NoError(t, err)
	check()

	require.NoError(t, ti.service.DeleteServerHeader(ctx, &gen.DeleteServerHeaderPayload{ID: headerID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	check()
}

// A server's headers and its credentials are separate: saving a header never
// makes a credential.
func TestServerHeaderWrites_CreateNoCredential(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"Authorization", "X-Api-Key"} {
		for _, forwarded := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestService(t)
				authCtx, ok := contextvalues.GetAuthContext(ctx)
				require.True(t, ok)
				fixtures := authclientbackfill.New(ti.conn)
				created := createSourceAndServer(t, ctx, ti)
				noCredential := func() {
					clients, err := fixtures.ListAuthClientSummariesFixture(ctx, authCtx.ActiveOrganizationID)
					require.NoError(t, err)
					require.Empty(t, clients)
				}

				headerID := setHeader(t, ctx, ti, created.RemoteMcpServer.ID, name, forwarded)
				noCredential()
				changeHeader(t, ctx, ti, headerID, name, noCredential)
			})
		}
	}
}

// Credentials that once followed a server's headers are left as they are when
// a header changes: still live, still offered, and with the copy they had.
func TestServerHeaderWrites_LeaveExistingCredentialsAlone(t *testing.T) {
	t.Parallel()

	for _, clientType := range []string{"static_credential", "remote_session"} {
		t.Run(clientType, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			fixtures := authclientbackfill.New(ti.conn)
			created := createSourceAndServer(t, ctx, ti)
			serverID := uuid.MustParse(created.McpServer.ID)
			headerID := setHeader(t, ctx, ti, created.RemoteMcpServer.ID, "X-Api-Key", false)

			var clientID uuid.UUID
			if clientType == "remote_session" {
				clientID = seedOAuthClient(t, ctx, ti)
			} else {
				var err error
				clientID, err = fixtures.SeedAuthClientFixture(ctx, authclientbackfill.SeedAuthClientFixtureParams{
					OrganizationID:        authCtx.ActiveOrganizationID,
					ProjectID:             uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
					ClientType:            clientType,
					Source:                "backfill",
					RemoteSessionClientID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
				})
				require.NoError(t, err)
			}
			require.NoError(t, fixtures.SeedAuthClientHeaderFixture(ctx, authclientbackfill.SeedAuthClientHeaderFixtureParams{
				AuthClientID:           clientID,
				OrganizationID:         authCtx.ActiveOrganizationID,
				Name:                   "X-Api-Key",
				IsRequired:             false,
				IsSecret:               true,
				Value:                  pgtype.Text{String: "copied", Valid: true},
				ValueFromRequestHeader: pgtype.Text{String: "", Valid: false},
			}))
			require.NoError(t, fixtures.SeedServerAuthClientLinkFixture(ctx, authclientbackfill.SeedServerAuthClientLinkFixtureParams{
				ProjectID:      *authCtx.ProjectID,
				OrganizationID: authCtx.ActiveOrganizationID,
				McpServerID:    serverID,
				AuthClientID:   clientID,
				Source:         "backfill",
			}))

			changeHeader(t, ctx, ti, headerID, "X-Api-Key", func() {
				client, err := fixtures.GetAuthClientFixture(ctx, clientID)
				require.NoError(t, err)
				require.False(t, client.Deleted)
				servers, err := fixtures.ListBackfillLinkedServersFixture(ctx, clientID)
				require.NoError(t, err)
				require.Equal(t, []uuid.UUID{serverID}, servers)
				copies, err := fixtures.ListAuthClientHeadersFixture(ctx, clientID)
				require.NoError(t, err)
				require.Len(t, copies, 1)
				require.Equal(t, "copied", copies[0].Value.String)
			})
		})
	}
}

// seedOAuthClient records an OAuth registration and the auth client derived
// from it.
func seedOAuthClient(t *testing.T, ctx context.Context, ti *testInstance) uuid.UUID {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	fixtures := authclientbackfill.New(ti.conn)
	issuerID := uuid.New()
	require.NoError(t, fixtures.SeedRemoteSessionIssuerFixture(ctx, authclientbackfill.SeedRemoteSessionIssuerFixtureParams{
		ID:        issuerID,
		ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Slug:      "rsi-" + issuerID.String()[:8],
		Issuer:    "https://issuer.example.com/" + issuerID.String()[:8],
		Name:      pgtype.Text{String: "", Valid: false},
	}))

	clientID := uuid.New()
	require.NoError(t, fixtures.SeedRemoteSessionClientFixture(ctx, authclientbackfill.SeedRemoteSessionClientFixtureParams{
		ID:                      clientID,
		ProjectID:               uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		OrganizationID:          pgtype.Text{String: authCtx.ActiveOrganizationID, Valid: true},
		RemoteSessionIssuerID:   issuerID,
		ClientID:                "client-" + clientID.String()[:8],
		CredentialOwner:         "subject",
		TokenEndpointAuthMethod: pgtype.Text{String: "", Valid: false},
	}))

	authClientID, err := fixtures.SeedAuthClientFixture(ctx, authclientbackfill.SeedAuthClientFixtureParams{
		OrganizationID:        authCtx.ActiveOrganizationID,
		ProjectID:             uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		ClientType:            "remote_session",
		Source:                "backfill",
		RemoteSessionClientID: uuid.NullUUID{UUID: clientID, Valid: true},
	})
	require.NoError(t, err)

	return authClientID
}

// Deleting or renaming a server's Authorization header retires the credential
// an earlier release derived from it only on a server EMA serves directly. The
// same edit leaves the credential on every other server, one sharing the
// source with an EMA server included.
func TestServerHeaderWrites_AuthorizationEditRetiresADerivedCredentialOnlyUnderEMA(t *testing.T) {
	t.Parallel()

	for _, edit := range []string{"delete", "rename"} {
		for _, servedByEMA := range []bool{true, false} {
			name := edit + " without EMA"
			if servedByEMA {
				name = edit + " under EMA"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestService(t)
				authCtx, ok := contextvalues.GetAuthContext(ctx)
				require.True(t, ok)
				organizationID, projectID := authCtx.ActiveOrganizationID, *authCtx.ProjectID
				fixtures := authclientbackfill.New(ti.conn)
				created := createSourceAndServer(t, ctx, ti)
				sourceID, serverID := uuid.MustParse(created.RemoteMcpServer.ID), uuid.MustParse(created.McpServer.ID)
				sibling := uuid.New()
				require.NoError(t, fixtures.SeedMCPServerFixture(ctx, authclientbackfill.SeedMCPServerFixtureParams{
					ID:                sibling,
					ProjectID:         projectID,
					Slug:              pgtype.Text{String: "sibling-" + sibling.String()[:8], Valid: true},
					RemoteMcpServerID: uuid.NullUUID{UUID: sourceID, Valid: true},
				}))

				// The credential an earlier release derived from the header.
				headerID := setHeader(t, ctx, ti, sourceID.String(), "Authorization", false)
				derived, err := fixtures.SeedAuthClientFixture(ctx, authclientbackfill.SeedAuthClientFixtureParams{
					OrganizationID: organizationID,
					ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
					ClientType:     authclientbackfill.TypeStaticCredential,
					Source:         authclientbackfill.SourceBackfill,
				})
				require.NoError(t, err)
				for _, server := range []uuid.UUID{serverID, sibling} {
					require.NoError(t, fixtures.SeedServerAuthClientLinkFixture(ctx, authclientbackfill.SeedServerAuthClientLinkFixtureParams{
						ProjectID:      projectID,
						OrganizationID: organizationID,
						McpServerID:    server,
						AuthClientID:   derived,
						Source:         authclientbackfill.SourceBackfill,
					}))
				}

				if servedByEMA {
					seedEMA(t, ctx, fixtures, organizationID, projectID, serverID, created.RemoteMcpServer.URL)
				}
				offers := func() []uuid.UUID {
					servers, err := fixtures.ListBackfillLinkedServersFixture(ctx, derived)
					require.NoError(t, err)
					return servers
				}

				// Saving a new value keeps the header, so the credential stays.
				_, err = ti.service.UpdateServerHeader(ctx, newUpdateServerHeaderPayload(headerID, "Authorization", func(p *gen.UpdateServerHeaderPayload) {
					p.Value, p.IsSecret = new("rotated-secret"), new(true)
				}))
				require.NoError(t, err)
				require.ElementsMatch(t, []uuid.UUID{serverID, sibling}, offers())

				if edit == "delete" {
					err = ti.service.DeleteServerHeader(ctx, &gen.DeleteServerHeaderPayload{ID: headerID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
				} else {
					_, err = ti.service.UpdateServerHeader(ctx, newUpdateServerHeaderPayload(headerID, "X-Api-Key", func(p *gen.UpdateServerHeaderPayload) {
						p.Value, p.IsSecret = new("rotated-secret"), new(true)
					}))
				}
				require.NoError(t, err)

				want := []uuid.UUID{serverID, sibling}
				if servedByEMA {
					want = []uuid.UUID{sibling}
				}
				require.ElementsMatch(t, want, offers())
				client, err := fixtures.GetAuthClientFixture(ctx, derived)
				require.NoError(t, err)
				require.False(t, client.Deleted, "the sibling still offers it")
			})
		}
	}
}

// seedEMA puts a server under EMA on its direct route.
func seedEMA(t *testing.T, ctx context.Context, fixtures *authclientbackfill.Queries, organizationID string, projectID, serverID uuid.UUID, resource string) {
	t.Helper()

	project := uuid.NullUUID{UUID: projectID, Valid: true}
	sessionIssuer, issuer, client := uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, fixtures.SeedUserSessionIssuerFixture(ctx, authclientbackfill.SeedUserSessionIssuerFixtureParams{ID: sessionIssuer, ProjectID: project, Slug: "usi-" + sessionIssuer.String()}))
	require.NoError(t, fixtures.SetServerUserSessionIssuerFixture(ctx, authclientbackfill.SetServerUserSessionIssuerFixtureParams{ID: serverID, UserSessionIssuerID: uuid.NullUUID{UUID: sessionIssuer, Valid: true}}))
	require.NoError(t, fixtures.SeedRemoteSessionIssuerFixture(ctx, authclientbackfill.SeedRemoteSessionIssuerFixtureParams{ID: issuer, ProjectID: project, Slug: "rsi-" + issuer.String(), Issuer: "https://issuer.example.test/" + issuer.String()}))
	require.NoError(t, fixtures.SeedRemoteSessionClientFixture(ctx, authclientbackfill.SeedRemoteSessionClientFixtureParams{
		ID:                      client,
		ProjectID:               project,
		OrganizationID:          pgtype.Text{String: organizationID, Valid: true},
		RemoteSessionIssuerID:   issuer,
		ClientID:                "client-" + client.String(),
		CredentialOwner:         "self",
		TokenEndpointAuthMethod: pgtype.Text{String: "client_secret_basic", Valid: true},
	}))
	_, err := fixtures.SeedEMABindingFixture(ctx, authclientbackfill.SeedEMABindingFixtureParams{
		ProjectID:             projectID,
		OrganizationID:        organizationID,
		UserSessionIssuerID:   sessionIssuer,
		RemoteSessionIssuerID: issuer,
		RemoteSessionClientID: uuid.NullUUID{UUID: client, Valid: true},
		Resource:              resource,
		RequestedScopes:       []string{"read"},
	})
	require.NoError(t, err)
}
