package remotesessions_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	orgclientsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_clients"
	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// A support session changes an organization client's legacy callback mode and
// nothing else.
func TestUpdateClient_SupportSessionChangesOnlyLegacyCallbackMode(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuerID := createRemoteIssuer(t, ctx, ti, "support-legacycb-org-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "support-legacycb-org-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "support-legacycb-org-client")
	supportCtx := supportSessionContext(t, ctx, "")

	enabled, disabled := true, false
	audience := "https://api.example.com"
	secret := "replacement-secret"

	before := remoteSessionTablesSnapshot(t, ctx, ti)
	_, err := ti.service.UpdateClient(supportCtx, &orgclientsgen.UpdateClientPayload{ID: clientID, ClientSecret: &secret})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.UpdateClient(supportCtx, &orgclientsgen.UpdateClientPayload{ID: clientID, LegacyCallbackURL: &enabled, Audience: &audience})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))

	updated, err := ti.service.UpdateClient(supportCtx, &orgclientsgen.UpdateClientPayload{ID: clientID, LegacyCallbackURL: &enabled})
	require.NoError(t, err)
	require.True(t, updated.LegacyCallbackURL)

	migrated, err := ti.service.UpdateClient(supportCtx, &orgclientsgen.UpdateClientPayload{ID: clientID, LegacyCallbackURL: &disabled})
	require.NoError(t, err)
	require.False(t, migrated.LegacyCallbackURL)
}

// A support session changes a project client's legacy callback mode and
// nothing else.
func TestUpdateRemoteSessionClient_SupportSessionChangesOnlyLegacyCallbackMode(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuerID := createRemoteIssuer(t, ctx, ti, "support-legacycb-project-issuer", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "support-legacycb-project-usi")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "support-legacycb-project-client")
	supportCtx := supportSessionContext(t, ctx, "")

	enabled := true
	displayName := "Renamed client"

	before := remoteSessionTablesSnapshot(t, ctx, ti)
	_, err := ti.service.UpdateRemoteSessionClient(supportCtx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, LegacyCallbackURL: &enabled, DisplayName: &displayName})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))

	updated, err := ti.service.UpdateRemoteSessionClient(supportCtx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, LegacyCallbackURL: &enabled})
	require.NoError(t, err)
	require.True(t, updated.LegacyCallbackURL)
}
