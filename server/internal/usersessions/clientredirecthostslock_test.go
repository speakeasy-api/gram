package usersessions_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/user_session_clients"
	projectgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// TestClientRedirectURIWritesWaitForIssuerChange covers a management write of
// client redirect URIs that races an issuer change. The write waits for the
// change and is checked against the committed issuer: a narrowed host list
// refuses the callbacks, and a move to another owner refuses the write so a
// retry is authorized against the new owner.
func TestClientRedirectURIWritesWaitForIssuerChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		write  string
		change string
		code   oops.Code
	}{
		{name: "create_hosts_narrowed", write: "create", change: "hosts", code: oops.CodeBadRequest},
		{name: "update_hosts_narrowed", write: "update", change: "hosts", code: oops.CodeBadRequest},
		{name: "create_issuer_moved", write: "create", change: "move", code: oops.CodeConflict},
		{name: "update_issuer_moved", write: "update", change: "move", code: oops.CodeConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			issuerID := seedIssuer(t, ctx, ti, "redirect-lock-"+tc.write)
			_, err := ti.service.UpdateUserSessionIssuer(ctx, &projectgen.UpdateUserSessionIssuerPayload{ID: issuerID.String(), AllowedRedirectHosts: []string{"agent.example.com"}})
			require.NoError(t, err)
			created, err := ti.service.CreateUserSessionClient(ctx, createClientPayload(issuerID.String(), "https://agent.example.com/cb"))
			require.NoError(t, err)

			// The issuer change holds the row lock until it commits.
			tx := testenv.BeginTx(t, ctx, ti.conn)
			changeIssuer(t, ctx, tx, tc.change, issuerID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

			done := make(chan error, 1)
			go func() {
				if tc.write == "create" {
					_, err := ti.service.CreateUserSessionClient(ctx, createClientPayload(issuerID.String(), "https://agent.example.com/cb"))
					done <- err
					return
				}
				_, err := ti.service.UpdateUserSessionClientRedirectURIs(ctx, updateRedirectURIsPayload(created.Client.ID, "https://agent.example.com/v2/cb"))
				done <- err
			}()
			testenv.WaitForQueryBlockedBy(t, ctx, ti.conn, testenv.BackendPID(tx), "%LockUserSessionIssuerRedirectHosts :one%")
			require.Empty(t, done, "the client write must wait for the issuer change")
			require.NoError(t, tx.Commit(ctx))

			requireOopsCode(t, <-done, tc.code)
			if tc.change == "hosts" {
				got, err := ti.service.GetUserSessionClient(ctx, &gen.GetUserSessionClientPayload{ID: created.Client.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
				require.NoError(t, err)
				require.Equal(t, []string{"https://agent.example.com/cb"}, got.RedirectUris, "no callback edit is persisted")
			}
			clients, err := repo.New(ti.conn).CountUserSessionIssuerClientsForMigration(ctx, repo.CountUserSessionIssuerClientsForMigrationParams{UserSessionIssuerID: issuerID, OrganizationID: authCtx.ActiveOrganizationID})
			require.NoError(t, err)
			require.EqualValues(t, 1, clients, "no client is created")
		})
	}
}

func changeIssuer(t *testing.T, ctx context.Context, tx pgx.Tx, change string, issuerID, projectID uuid.UUID, organizationID string) {
	t.Helper()
	if change == "hosts" {
		_, err := repo.New(tx).UpdateUserSessionIssuer(ctx, repo.UpdateUserSessionIssuerParams{AllowedRedirectHosts: []string{"other.example.com"}, ID: issuerID, ProjectID: projectID})
		require.NoError(t, err)
		return
	}
	_, err := repo.New(tx).SetOrganizationManagedUserSessionIssuerProject(ctx, repo.SetOrganizationManagedUserSessionIssuerProjectParams{
		ProjectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, OrganizationID: organizationID, ID: issuerID,
	})
	require.NoError(t, err)
}
