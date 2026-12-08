package platformmcp

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

type clientAdmissionInventoryFixture struct {
	service        *ClientAdmissionService
	principal      Principal
	project        ResolvedProject
	registrationID uuid.UUID
	issuerID       uuid.UUID
}

func newClientAdmissionInventoryFixture(t *testing.T, ctx context.Context, name string) (clientAdmissionInventoryFixture, *usersessionsrepo.Queries) {
	t.Helper()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_client_admission_"+name)
	require.NoError(t, err)
	connected, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := registrationRequest(project, "admission-"+name, "admission-"+name+"-key")
	receipt, err := store.BeginReceipt(ctx, connected, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, connected, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, connected, project, request, receipt, "https://reviewed.example.test/admission-"+name)
	require.NoError(t, err)
	service := NewClientAdmissionService(conn, audit.NewLogger())
	registration, err := admissionTestRegistration(ctx, conn, connected, project, receipt.RegistrationID.UUID)
	require.NoError(t, err)
	return clientAdmissionInventoryFixture{
		service: service, principal: connected, project: project,
		registrationID: receipt.RegistrationID.UUID, issuerID: registration.UserSessionIssuerID.UUID,
	}, usersessionsrepo.New(conn)
}

// A metadata refresh that changes a client's stored callbacks must not slip
// between a confirmed write's review check and its commit.
func TestClientAdmissionWriteSerializesWithCallbackRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx, queries := newClientAdmissionInventoryFixture(t, ctx, "refresh_race")
	conn := fx.service.db

	cimd, err := queries.UpsertUserSessionClientFromCIMD(ctx, usersessionsrepo.UpsertUserSessionClientFromCIMDParams{
		UserSessionIssuerID: fx.issuerID, ClientID: "https://client.example.test/metadata.json", ClientName: "Metadata app",
		RedirectUris: []string{"https://app.example.test/callback"}, CacheTtlSeconds: 3600,
		ClientIDMetadataEtag: pgtype.Text{}, TokenEndpointAuthMethod: "none", ClientJwks: nil, ClientJwksUri: pgtype.Text{},
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(conn).SetUserSessionClientProjectFixture(ctx, testrepo.SetUserSessionClientProjectFixtureParams{
		ID: cimd.ID, ProjectID: fx.project.ID,
	}))
	refresh := func(q *usersessionsrepo.Queries, callback string) error {
		_, err := q.UpdateUserSessionClientFromCIMD(ctx, usersessionsrepo.UpdateUserSessionClientFromCIMDParams{
			ClientName: "Metadata app", RedirectUris: []string{callback}, TokenEndpointAuthMethod: "none",
			ClientJwks: nil, ClientJwksUri: pgtype.Text{}, CacheTtlSeconds: 3600, ClientIDMetadataEtag: pgtype.Text{},
			ID: cimd.ID, ProjectID: fx.project.ID, OrganizationID: fx.principal.OrganizationID,
		})
		if err != nil {
			return fmt.Errorf("refresh metadata client: %w", err)
		}
		return nil
	}

	proposed := []string{"app.example.test"}
	preview, err := fx.service.Get(ctx, fx.principal, fx.project, fx.registrationID, proposed, allowIssuer)
	require.NoError(t, err)
	require.Empty(t, preview.RedirectHostPreview.AffectedClients)

	// The refresh moves the only callback off the reviewed host and is still
	// uncommitted when the write checks its review: the write waits for it,
	// sees the moved callback, and refuses the token computed before it.
	inFlight := testenv.BeginTx(t, ctx, conn)
	require.NoError(t, refresh(usersessionsrepo.New(inFlight), "https://moved.example.test/callback"))
	written := make(chan error, 1)
	go func() {
		_, err := fx.service.Set(ctx, fx.principal, fx.project, fx.registrationID, ClientAdmissionChange{AllowedRedirectHosts: proposed, RedirectHostReviewToken: preview.RedirectHostPreview.ReviewToken}, allowIssuer)
		written <- err
	}()
	testenv.WaitForQueryBlockedBy(t, ctx, conn, testenv.BackendPID(inFlight), "%LockPlatformMCPIssuerRedirectClients :many%")
	require.NoError(t, inFlight.Commit(ctx))
	require.ErrorIs(t, <-written, ErrClientAdmissionStaleReview)
	stored, err := fx.service.Get(ctx, fx.principal, fx.project, fx.registrationID, nil, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, &[]string{}, stored.AllowedRedirectHosts, "the stale review changed nothing")

	// The reverse order: callbacks locked for a write hold a refresh until the
	// write commits, so the refresh cannot change what the write reviewed.
	holder := testenv.BeginTx(t, ctx, conn)
	_, err = fx.service.registeredRedirectClients(ctx, holder, fx.issuerID, fx.principal.OrganizationID, true)
	require.NoError(t, err)
	refreshed := make(chan error, 1)
	go func() { refreshed <- refresh(queries, "https://later.example.test/callback") }()
	testenv.WaitForQueryBlockedBy(t, ctx, conn, testenv.BackendPID(holder), "%UpdateUserSessionClientFromCIMD :one%")
	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, <-refreshed)
}

// An inventory too large for a tool result is never truncated: the settings
// stay readable, and host changes are refused rather than reviewed in part.
func TestClientAdmissionRefusesAnInventoryTooLargeToReview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	for _, tc := range []struct {
		name string
		seed func(t *testing.T, create func(id string, redirects []string))
	}{
		{name: "count", seed: func(t *testing.T, create func(string, []string)) {
			t.Helper()
			for i := range redirectInventoryLimit + 1 {
				create(fmt.Sprintf("client-%d", i), []string{fmt.Sprintf("https://app-%d.example.test/callback", i)})
			}
		}},
		{name: "size", seed: func(t *testing.T, create func(string, []string)) {
			t.Helper()
			label := strings.Repeat("h", 50)
			redirects := make([]string, 0, 1200)
			for i := range 1200 {
				redirects = append(redirects, fmt.Sprintf("https://%s-%d.example.test/callback", label, i))
			}
			create("wide-client", redirects)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx, queries := newClientAdmissionInventoryFixture(t, ctx, "too_large_"+tc.name)
			tc.seed(t, func(id string, redirects []string) {
				_, err := queries.CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
					UserSessionIssuerID: fx.issuerID, ClientID: id, ClientName: id,
					RedirectUris: redirects, TokenEndpointAuthMethod: "none",
				})
				require.NoError(t, err)
			})

			read, err := fx.service.Get(ctx, fx.principal, fx.project, fx.registrationID, nil, allowIssuer)
			require.NoError(t, err, "a plain read still reports the settings")
			require.Nil(t, read.RegisteredRedirectClients)
			require.Equal(t, redirectInventoryOmittedTooLarge, read.RegisteredRedirectClientsOmitted)
			require.Equal(t, &[]string{}, read.AllowedRedirectHosts)

			_, err = fx.service.Get(ctx, fx.principal, fx.project, fx.registrationID, []string{"app-1.example.test"}, allowIssuer)
			require.ErrorIs(t, err, ErrClientAdmissionInventoryTooLarge)
			_, err = fx.service.Set(ctx, fx.principal, fx.project, fx.registrationID, ClientAdmissionChange{AllowedRedirectHosts: []string{"app-1.example.test"}, RedirectHostReviewToken: "any-token"}, allowIssuer)
			require.ErrorIs(t, err, ErrClientAdmissionInventoryTooLarge)
			result, ok := clientAdmissionToolError(ErrClientAdmissionInventoryTooLarge)
			require.True(t, ok)
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.Contains(t, text.Text, "redirect_host_inventory_too_large")
		})
	}
}
