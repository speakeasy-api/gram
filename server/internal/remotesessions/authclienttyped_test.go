package remotesessions_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// An organization whose outbound OAuth migration already ran keeps setting up
// servers through the ordinary writers. Each association they add has to get
// its typed auth client and server link in the same transaction: the typed
// resolver serves only those, and nothing else records them until another
// backfill run.

// migrateOrganization runs the auth client backfill for the test's
// organization, the state a migrated organization is in.
func migrateOrganization(t *testing.T, ctx context.Context, ti *testInstance) {
	t.Helper()
	_, err := authclientbackfill.Run(ctx, ti.conn, authclientbackfill.Options{OrganizationID: activeOrganizationID(t, ctx), Apply: true, PageSize: 0})
	require.NoError(t, err)
}

// requireTypedClient checks the registration's backfilled personal client
// exists and the server offers it, returning its id.
func requireTypedClient(t *testing.T, ctx context.Context, ti *testInstance, registration, serverID uuid.UUID) uuid.UUID {
	t.Helper()
	orgID := activeOrganizationID(t, ctx)
	want := authclientbackfill.OAuthClientID(orgID, registration, authclientbackfill.TypeRemoteSession)
	state, err := authclientbackfill.New(ti.conn).GetAuthClientFixture(ctx, want)
	require.NoError(t, err, "the registration has no typed client")
	require.Equal(t, authclientbackfill.TypeRemoteSession, state.ClientType)
	require.False(t, state.Deleted)
	links, err := authclientbackfill.New(ti.conn).ListServerAuthClientsFixture(ctx, serverID)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{want}, links, "the server does not offer the typed client")
	return want
}

// requireReady checks a dry run of the backfill finds nothing left to record.
func requireReady(t *testing.T, ctx context.Context, ti *testInstance) {
	t.Helper()
	dry, err := authclientbackfill.Run(ctx, ti.conn, authclientbackfill.Options{OrganizationID: activeOrganizationID(t, ctx), Apply: false, PageSize: 0})
	require.NoError(t, err)
	require.Empty(t, dry.PhaseErrors)
	require.Zero(t, dry.PendingClients, "a dry run still plans a client")
	require.Zero(t, dry.PendingLinks, "a dry run still plans a link")
	require.Zero(t, dry.PendingHeaders, "a dry run plans no scope set")
	require.Zero(t, dry.Gaps)
	require.Zero(t, dry.PendingSelectionMappings, "a choice still needs its typed client named")
}

// recordSelectionFixture exercises the selection repository query with a synthetic
// credential ID. It does not mint a credential or exercise request enforcement.
func recordSelectionFixture(t *testing.T, ctx context.Context, ti *testInstance, userIssuerID, serverID, registrationID, authClientID uuid.UUID) uuid.NullUUID {
	t.Helper()
	credentialID := uuid.New()
	_, err := usersessionsrepo.New(ti.conn).RecordUpstreamClientSelections(ctx, usersessionsrepo.RecordUpstreamClientSelectionsParams{
		UserSessionIssuerID: userIssuerID,
		CredentialKind:      upstreamclients.CredentialKindUserSession,
		CredentialID:        credentialID,
		Source:              upstreamclients.SelectionSourceIssuance,
		PickedMcpServerIds:  []uuid.UUID{serverID},
		PickedClientIds:     []uuid.UUID{registrationID},
		PickedAuthClientIds: []uuid.UUID{authClientID},
		TypedOnly:           true,
	})
	require.NoError(t, err)
	choice, err := authclientbackfill.New(ti.conn).GetSelectionFixture(ctx, authclientbackfill.GetSelectionFixtureParams{
		CredentialID: credentialID,
		McpServerID:  serverID,
	})
	require.NoError(t, err, "the selection query recorded no choice for the server")
	return choice.AuthClientID
}

func TestCommitServerIdentityConfigurationRecordsTheTypedClientAfterMigration(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	migrateOrganization(t, ctx, ti)
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "typed-commit-issuer")
	target, _ := sourceBackedTarget(t, ctx, ti, "typed-commit-target", userIssuerID)
	providerID := createServerIdentityProvider(t, ctx, ti, "typed-commit-provider", "", false, []string{"none"})

	// The ordinary setup: a new personal registration for the server.
	result, err := ti.service.CommitServerIdentityConfiguration(ctx, manualExistingProviderIdentityPayload(target, providerID, "typed-commit-client"))
	require.NoError(t, err)
	registration, err := uuid.Parse(result.Client.ID)
	require.NoError(t, err)

	authClientID := requireTypedClient(t, ctx, ti, registration, target)

	require.Equal(t, uuid.NullUUID{UUID: authClientID, Valid: true}, recordSelectionFixture(t, ctx, ti, userIssuerID, target, registration, authClientID),
		"the selection query records the choice without its typed client")
	requireReady(t, ctx, ti)

	// Configuring the same client again is idempotent.
	_, err = ti.service.CommitServerIdentityConfiguration(ctx, existingServerIdentityPayload(target, providerID, registration))
	require.NoError(t, err)
	require.Equal(t, authClientID, requireTypedClient(t, ctx, ti, registration, target))
	requireReady(t, ctx, ti)
}

// Another organization's servers are never named by a write in this one.
func TestCommitServerIdentityConfigurationRecordsNothingForAnotherServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	migrateOrganization(t, ctx, ti)
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "typed-scope-issuer")
	target, _ := sourceBackedTarget(t, ctx, ti, "typed-scope-target", userIssuerID)
	otherOrg := createOrganization(t, ctx, ti.conn, "typed-scope-other-org")
	otherAuth := &contextvalues.AuthContext{ActiveOrganizationID: otherOrg}
	otherCtx := contextvalues.SetAuthContext(ctx, otherAuth)
	otherProject := createProject(t, otherCtx, ti.conn, "typed-scope-other-project")
	otherAuth.ProjectID = &otherProject
	require.NotEqual(t, activeOrganizationID(t, ctx), otherOrg)
	require.NotEqual(t, projectIDFromContext(t, ctx), otherProject)
	bystander, _ := sourceBackedTarget(t, otherCtx, ti, "typed-scope-bystander", createUserSessionIssuer(t, otherCtx, ti.conn, "typed-scope-other"))
	providerID := createServerIdentityProvider(t, ctx, ti, "typed-scope-provider", "", false, []string{"none"})

	_, err := ti.service.CommitServerIdentityConfiguration(ctx, manualExistingProviderIdentityPayload(target, providerID, "typed-scope-client"))
	require.NoError(t, err)

	links, err := authclientbackfill.New(ti.conn).ListServerAuthClientsFixture(ctx, bystander)
	require.NoError(t, err)
	require.Empty(t, links, "a server the write never touched offers the new client")
}

// Intercept only the conditional link write; all capture, client creation,
// savepoints and transaction completion still execute against PostgreSQL.
type failedAssociationPool struct {
	*pgxpool.Pool
	linkErr  error
	attempts int
}

func (p *failedAssociationPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.Pool.Begin(ctx) //nolint:glint // notestingrawsql: transaction decorator injects a conditional association-write failure.
	if err != nil {
		return nil, fmt.Errorf("begin intercepted association transaction: %w", err)
	}
	return &failedAssociationTx{Tx: tx, pool: p}, nil
}

type failedAssociationTx struct {
	pgx.Tx
	pool *failedAssociationPool
}

func (tx *failedAssociationTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "-- name: LinkAuthClientToServer ") {
		tx.pool.attempts++
		return pgconn.NewCommandTag("INSERT 0 0"), tx.pool.linkErr
	}
	tag, err := tx.Tx.Exec(ctx, sql, args...) //nolint:glint // notestingrawsql: forwards generated SQL unchanged outside the injected association failure.
	if err != nil {
		return tag, fmt.Errorf("execute intercepted association transaction: %w", err)
	}
	return tag, nil
}

func TestExplicitCaptureRollsBackWhenTypedStateFails(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"exhausted race", "write failure"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			migrateOrganization(t, ctx, ti)
			projectID := projectIDFromContext(t, ctx)
			orgID := activeOrganizationID(t, ctx)
			issuer := createUserSessionIssuer(t, ctx, ti.conn, "rollback-issuer")
			target, _ := sourceBackedTarget(t, ctx, ti, "rollback-target", issuer)
			provider := createServerIdentityProvider(t, ctx, ti, "rollback-provider", "", false, []string{"none"})
			registration := createServerIdentityClient(t, ctx, ti, "rollback-client", provider, false)
			pool := &failedAssociationPool{Pool: ti.conn}
			if name == "write failure" {
				pool.linkErr = errors.New("injected link failure")
			}
			err := upstreamclients.CaptureSoleConsumers(ctx, pool, orgID, projectID, []uuid.UUID{issuer}, []uuid.UUID{registration})
			require.Error(t, err)
			if pool.linkErr != nil {
				require.ErrorIs(t, err, pool.linkErr)
				require.Equal(t, 1, pool.attempts)
			} else {
				var retryable *oops.ShareableError
				require.ErrorAs(t, err, &retryable)
				require.True(t, retryable.IsTemporary(ctx))
				requireOopsCode(t, err, oops.CodeUnavailable)
				require.Equal(t, 2, pool.attempts, "both bounded link attempts must race")
			}
			require.Empty(t, associatedClients(t, ctx, ti.conn, projectID, target), "capture must roll back")
			clientID := authclientbackfill.OAuthClientID(orgID, registration, authclientbackfill.TypeRemoteSession)
			_, err = authclientbackfill.New(ti.conn).GetAuthClientFixture(ctx, clientID)
			require.ErrorIs(t, err, pgx.ErrNoRows, "typed client inserted before the failed link must roll back")
			// Capture uses ON CONFLICT DO NOTHING RETURNING. If the failed capture
			// had committed, this retry would not synchronize that association again.
			require.NoError(t, upstreamclients.CaptureSoleConsumers(ctx, ti.conn, orgID, projectID, []uuid.UUID{issuer}, []uuid.UUID{registration}))
			require.Equal(t, []uuid.UUID{registration}, associatedClients(t, ctx, ti.conn, projectID, target))
			require.Equal(t, clientID, requireTypedClient(t, ctx, ti, registration, target))
			requireReady(t, ctx, ti)
		})
	}
}

// sourceBackedTarget creates a remote source with an MCP server in front of
// it, the shape a server identity configuration is committed against, and
// returns both ids.
func sourceBackedTarget(t *testing.T, ctx context.Context, ti *testInstance, slug string, userIssuerID uuid.UUID) (serverID, sourceID uuid.UUID) {
	t.Helper()

	projectID := projectIDFromContext(t, ctx)
	source, err := remotemcprepo.New(ti.conn).CreateServer(ctx, remotemcprepo.CreateServerParams{
		ID:            uuid.New(),
		ProjectID:     projectID,
		Name:          conv.ToPGText(slug),
		Slug:          conv.ToPGText(slug),
		TransportType: "streamable-http",
		Url:           "http://127.0.0.1:0/" + slug,
	})
	require.NoError(t, err)

	server, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           projectID,
		Name:                conv.ToPGText(slug),
		Slug:                conv.ToPGText(slug),
		UserSessionIssuerID: conv.ToNullUUID(userIssuerID),
		RemoteMcpServerID:   conv.ToNullUUID(source.ID),
		Visibility:          "private",
	})
	require.NoError(t, err)

	return server.ID, source.ID
}
