package remotesessions_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	issuersgen "github.com/speakeasy-api/gram/server/gen/remote_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// remoteSessionTablesSnapshot captures every remote session issuer and client
// the project lists, so a refused call can be shown to have written nothing.
func remoteSessionTablesSnapshot(t *testing.T, ctx context.Context, ti *testInstance) string {
	t.Helper()
	issuers, err := ti.service.ListRemoteSessionIssuers(ctx, &issuersgen.ListRemoteSessionIssuersPayload{})
	require.NoError(t, err)
	clients, err := ti.service.ListRemoteSessionClients(ctx, &clientsgen.ListRemoteSessionClientsPayload{})
	require.NoError(t, err)
	snapshot, err := json.Marshal([]any{issuers, clients})
	require.NoError(t, err)
	return string(snapshot)
}

// supportSessionContext returns ctx as a validated support session on the
// given organization.
func supportSessionContext(t *testing.T, ctx context.Context, supportOrganizationID string) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = supportOrganizationID
	if supportOrganizationID == "" {
		supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	}
	return contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
}

// requireSupportSessionRefusal asserts the refusal a support session receives.
func requireSupportSessionRefusal(t *testing.T, err error) {
	t.Helper()
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "while impersonating an organization")
}

func TestProjectRemoteSessionRoutes_RefuseSupportSessions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		call func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance)
	}{
		{
			name: "create issuer",
			call: func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance) {
				t.Helper()
				before := remoteSessionTablesSnapshot(t, ctx, ti)
				_, err := ti.service.CreateRemoteSessionIssuer(supportCtx, newIssuerPayload("support-create-issuer"))
				require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
				requireSupportSessionRefusal(t, err)
			},
		},
		{
			name: "update issuer",
			call: func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance) {
				t.Helper()
				issuerID := createRemoteIssuer(t, ctx, ti, "support-update-issuer", "")
				before := remoteSessionTablesSnapshot(t, ctx, ti)
				issuer := "https://idp.example.com/other"
				_, err := ti.service.UpdateRemoteSessionIssuer(supportCtx, &issuersgen.UpdateRemoteSessionIssuerPayload{
					ID:     issuerID,
					Issuer: &issuer,
				})
				require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
				requireSupportSessionRefusal(t, err)
			},
		},
		{
			name: "refresh issuer metadata",
			call: func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance) {
				t.Helper()
				issuerID := createRemoteIssuer(t, ctx, ti, "support-refresh-issuer", "")
				before := remoteSessionTablesSnapshot(t, ctx, ti)
				_, err := ti.service.RefreshRemoteSessionIssuerMetadata(supportCtx, &issuersgen.RefreshRemoteSessionIssuerMetadataPayload{ID: issuerID})
				require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
				requireSupportSessionRefusal(t, err)
			},
		},
		{
			name: "create client",
			call: func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance) {
				t.Helper()
				issuerID := createRemoteIssuer(t, ctx, ti, "support-create-client", "")
				userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "support-create-client-usi")
				before := remoteSessionTablesSnapshot(t, ctx, ti)
				secret := "support-client-secret"
				_, err := ti.service.CreateRemoteSessionClient(supportCtx, &clientsgen.CreateRemoteSessionClientPayload{
					RemoteSessionIssuerID: issuerID,
					UserSessionIssuerIds:  []string{userIssuerID.String()},
					ClientID:              "support-client-id",
					ClientSecret:          &secret,
				})
				require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
				requireSupportSessionRefusal(t, err)
			},
		},
		{
			name: "create CIMD client",
			call: func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance) {
				t.Helper()
				issuerID := createCIMDIssuer(t, ctx, ti, "support-create-cimd", "https://idp.example.com/authorize", "https://idp.example.com/token")
				userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "support-create-cimd-usi")
				before := remoteSessionTablesSnapshot(t, ctx, ti)
				_, err := ti.service.CreateCimd(supportCtx, &clientsgen.CreateCimdPayload{
					RemoteSessionIssuerID: issuerID.String(),
					UserSessionIssuerIds:  []string{userIssuerID.String()},
					Scope:                 []string{"openid"},
				})
				require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
				requireSupportSessionRefusal(t, err)
			},
		},
		{
			name: "update client",
			call: func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance) {
				t.Helper()
				issuerID := createRemoteIssuer(t, ctx, ti, "support-update-client", "")
				userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "support-update-client-usi")
				clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "support-update-client-id")
				before := remoteSessionTablesSnapshot(t, ctx, ti)
				secret := "replacement-secret"
				_, err := ti.service.UpdateRemoteSessionClient(supportCtx, &clientsgen.UpdateRemoteSessionClientPayload{
					ID:           clientID,
					ClientSecret: &secret,
				})
				require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
				requireSupportSessionRefusal(t, err)
			},
		},
		{
			name: "attach key set",
			call: func(t *testing.T, ctx, supportCtx context.Context, ti *testInstance) {
				t.Helper()
				organizationID := activeOrganizationID(t, ctx)
				ti.enableCustomerManagedKeys(t, ctx, organizationID)
				issuerID := createRemoteIssuer(t, ctx, ti, "support-attach-keyset", "")
				userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "support-attach-keyset-usi")
				clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "support-attach-keyset-client")
				setID := createJsonWebKeySet(t, ctx, ti.conn, organizationID, "support-attach-keyset-set")
				before := remoteSessionTablesSnapshot(t, ctx, ti)
				_, err := ti.service.AttachKeySet(supportCtx, &clientsgen.AttachKeySetPayload{
					ID:              clientID,
					JSONWebKeySetID: setID.String(),
				})
				require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
				requireSupportSessionRefusal(t, err)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			supportCtx := supportSessionContext(t, ctx, "")

			tt.call(t, ctx, supportCtx, ti)
		})
	}

	t.Run("admin with a support session on another organization creates an issuer", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestService(t)
		ownOrgCtx := supportSessionContext(t, ctx, "other-organization")

		created, err := ti.service.CreateRemoteSessionIssuer(ownOrgCtx, newIssuerPayload("own-org-issuer"))
		require.NoError(t, err)
		require.NotEmpty(t, created.ID)
	})
}
