package usersessions_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

var newOrgIssuerActor = urn.NewPrincipal(urn.PrincipalTypeUser, "user_issuer_fixture")

// newOrgCreateAndProvisionTx inserts an organization row in tx the way every
// creation path does, optionally seeds its new-organization entitlements, and
// provisions its issuer. It does not commit and uses no require, so a
// goroutine can call it.
func newOrgCreateAndProvisionTx(ctx context.Context, tx pgx.Tx, organizationID string, seedNewDefaults bool) error {
	if _, _, err := orgrepo.New(tx).UpsertOrganizationMetadataWithCreation(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID: organizationID, Name: "Issuer Fixture", Slug: organizationID,
		WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{}, CreationSource: pgtype.Text{}, DefaultHost: pgtype.Text{},
	}); err != nil {
		return fmt.Errorf("create organization: %w", err)
	}
	if seedNewDefaults {
		if err := productfeatures.SeedNewOrganizationDefaultsTx(ctx, tx, organizationID); err != nil {
			return fmt.Errorf("seed defaults: %w", err)
		}
	}
	if err := usersessions.ProvisionNewOrganizationIssuerTx(ctx, tx, audit.NewLogger(), testHosts, organizationID, newOrgIssuerActor, new("issuer@example.test")); err != nil {
		return fmt.Errorf("provision: %w", err)
	}
	return nil
}

// newOrgCreateAndProvision runs newOrgCreateAndProvisionTx in its own
// committed transaction.
func newOrgCreateAndProvision(t *testing.T, conn *pgxpool.Pool, organizationID string, seedNewDefaults bool) {
	t.Helper()

	ctx := t.Context()
	tx := testenv.BeginTx(t, ctx, conn)
	require.NoError(t, newOrgCreateAndProvisionTx(ctx, tx, organizationID, seedNewDefaults))
	require.NoError(t, tx.Commit(ctx))
}

// newOrgIssuers lists the organization's live organization-level issuers.
func newOrgIssuers(t *testing.T, conn *pgxpool.Pool, organizationID string) []usersessionsrepo.ListOrganizationUserSessionIssuersRow {
	t.Helper()

	rows, err := usersessionsrepo.New(conn).ListOrganizationUserSessionIssuers(t.Context(), usersessionsrepo.ListOrganizationUserSessionIssuersParams{
		OrganizationID:         organizationID,
		IncludeOrganizational:  true,
		IncludeProjectSpecific: false,
		Cursor:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		LimitValue:             10,
	})
	require.NoError(t, err)
	return rows
}

func TestProvisionNewOrganizationIssuerTx_CreatesAuditedOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "new_org_issuer_creates")
	require.NoError(t, err)
	before, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)

	newOrgCreateAndProvision(t, conn, "org-issuer-creates", true)

	issuers := newOrgIssuers(t, conn, "org-issuer-creates")
	require.Len(t, issuers, 1)
	issuer := issuers[0].UserSessionIssuer
	require.Equal(t, usersessions.NewOrganizationIssuerSlug, issuer.Slug)
	require.Equal(t, "interactive", issuer.AuthnChallengeMode)
	require.False(t, issuer.ProjectID.Valid)
	require.Equal(t, (sessionlimits.DefaultIssuerMaximumHours * time.Hour).Microseconds(), issuer.SessionDuration.Microseconds)
	require.Equal(t, pgtype.Int4{Int32: sessionlimits.DefaultIssuerInactivitySeconds, Valid: true}, issuer.SessionInactivityTimeoutSeconds)

	after, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	require.Equal(t, before+1, after)
	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionUserSessionIssuerCreate, issuer.ID.String())
	require.NoError(t, err)
	require.Equal(t, "org-issuer-creates", record.OrganizationID)
	require.False(t, record.ProjectID.Valid)
	require.Equal(t, newOrgIssuerActor.ID, record.ActorID)
	require.Equal(t, string(newOrgIssuerActor.Type), record.ActorType)
}

// The sign-in is served on the server URL even when the deployment has an
// authentication host.
func TestProvisionNewOrganizationIssuerTx_CreatesSharedIssuerOnServerURL(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "new_org_issuer_shared")
	require.NoError(t, err)

	newOrgCreateAndProvision(t, conn, "org-issuer-shared", true)

	issuers := newOrgIssuers(t, conn, "org-issuer-shared")
	require.Len(t, issuers, 1)
	issuer := issuers[0].UserSessionIssuer
	require.True(t, authserver.IssuerInSharedMode(issuer))
	require.False(t, issuer.UseAuthenticationHost)
	require.False(t, authserver.IssuerURLPinned(issuer))
	shared, err := testHosts.SharedAuthorizationServer(issuer)
	require.NoError(t, err)
	require.Equal(t, testServerURL+authserver.SharedPath(issuer.ID), shared.IssuerURL)
}

// Local development has no authentication host; the sign-in resolves on the
// server URL there too.
func TestProvisionOrganizationIssuer_SharedOnServerURLWithoutAuthenticationHost(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "org_issuer_no_auth_host")
	require.NoError(t, err)
	tx := testenv.BeginTx(t, ctx, conn)
	_, _, err = orgrepo.New(tx).UpsertOrganizationMetadataWithCreation(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID: "org-no-auth-host", Name: "Issuer Fixture", Slug: "org-no-auth-host",
		WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{}, CreationSource: pgtype.Text{}, DefaultHost: pgtype.Text{},
	})
	require.NoError(t, err)
	require.NoError(t, productfeatures.SeedNewOrganizationDefaultsTx(ctx, tx, "org-no-auth-host"))
	require.NoError(t, tx.Commit(ctx))

	localHosts := authserver.Hosts{ServerURL: testServerURL, AuthenticationHostBaseURL: "", PlatformHosts: nil}
	created, err := usersessions.ProvisionOrganizationIssuer(ctx, conn, audit.NewLogger(), localHosts, "org-no-auth-host", newOrgIssuerActor, nil)
	require.NoError(t, err)
	require.True(t, created)

	issuers := newOrgIssuers(t, conn, "org-no-auth-host")
	require.Len(t, issuers, 1)
	issuer := issuers[0].UserSessionIssuer
	require.True(t, authserver.IssuerInSharedMode(issuer))
	require.False(t, issuer.UseAuthenticationHost)
	shared, err := localHosts.SharedAuthorizationServer(issuer)
	require.NoError(t, err)
	require.Equal(t, testServerURL+authserver.SharedPath(issuer.ID), shared.IssuerURL)
}

func TestProvisionOrganizationIssuer_CreatesOnceForExistingOrganization(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "existing_org_issuer")
	require.NoError(t, err)
	tx := testenv.BeginTx(t, ctx, conn)
	_, _, err = orgrepo.New(tx).UpsertOrganizationMetadataWithCreation(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID: "org-existing-issuer", Name: "Issuer Fixture", Slug: "org-existing-issuer",
		WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{}, CreationSource: pgtype.Text{}, DefaultHost: pgtype.Text{},
	})
	require.NoError(t, err)
	require.NoError(t, productfeatures.SeedNewOrganizationDefaultsTx(ctx, tx, "org-existing-issuer"))
	require.NoError(t, tx.Commit(ctx))

	created, err := usersessions.ProvisionOrganizationIssuer(ctx, conn, audit.NewLogger(), testHosts, "org-existing-issuer", newOrgIssuerActor, nil)
	require.NoError(t, err)
	require.True(t, created)

	created, err = usersessions.ProvisionOrganizationIssuer(ctx, conn, audit.NewLogger(), testHosts, "org-existing-issuer", newOrgIssuerActor, nil)
	require.NoError(t, err)
	require.False(t, created)

	issuers := newOrgIssuers(t, conn, "org-existing-issuer")
	require.Len(t, issuers, 1)
	require.True(t, authserver.IssuerInSharedMode(issuers[0].UserSessionIssuer))
}

func TestProvisionNewOrganizationIssuerTx_SecondCallCreatesNothing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "new_org_issuer_repeat")
	require.NoError(t, err)
	newOrgCreateAndProvision(t, conn, "org-issuer-repeat", true)
	before, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)

	// The second creator of the same organization finds its row and its issuer.
	newOrgCreateAndProvision(t, conn, "org-issuer-repeat", true)

	require.Len(t, newOrgIssuers(t, conn, "org-issuer-repeat"), 1)
	after, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

// Signup and the WorkOS mirror can create the same organization at once. The
// second transaction blocks on the first one's organization row, and must then
// see the issuer the first committed.
func TestProvisionNewOrganizationIssuerTx_ConcurrentCreatorsCreateOne(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "new_org_issuer_race")
	require.NoError(t, err)
	const organizationID = "org-issuer-race"

	first := testenv.BeginTx(t, ctx, conn)
	require.NoError(t, newOrgCreateAndProvisionTx(ctx, first, organizationID, true))

	second := make(chan error, 1)
	secondTx := testenv.BeginTx(t, ctx, conn)
	go func() {
		if err := newOrgCreateAndProvisionTx(ctx, secondTx, organizationID, true); err != nil {
			second <- err
			return
		}
		second <- secondTx.Commit(ctx)
	}()

	// Commit only once the second creator is blocked on the first one's row.
	testenv.WaitForBackendsBlockedBy(t, ctx, conn, testenv.BackendPID(first), 1)
	require.NoError(t, first.Commit(ctx))

	require.NoError(t, <-second)
	require.Len(t, newOrgIssuers(t, conn, organizationID), 1)
}
