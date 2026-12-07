package admin

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const day = 24 * time.Hour

type staleClientFixture struct {
	t       *testing.T
	queries *repo.Queries
	issuer  uuid.UUID
}

func newStaleClientFixture(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgID string) *staleClientFixture {
	t.Helper()

	seedOrg(t, ctx, conn, orgFixture{id: orgID, name: "Stale " + orgID, slug: "stale-" + orgID, whitelisted: true})
	queries := repo.New(conn)
	issuer, err := queries.AdminInsertUserSessionIssuerFixture(ctx, repo.AdminInsertUserSessionIssuerFixtureParams{
		OrganizationID: conv.ToPGText(orgID),
		Slug:           "issuer-" + orgID,
	})
	require.NoError(t, err)

	return &staleClientFixture{t: t, queries: queries, issuer: issuer}
}

func ago(d time.Duration) pgtype.Timestamptz {
	return conv.ToPGTimestamptz(time.Now().Add(-d))
}

// client registers a client createdAgo before now. A non-empty metadataURI
// makes it a Client ID Metadata Document client.
func (f *staleClientFixture) client(ctx context.Context, name string, createdAgo time.Duration, metadataURI string) uuid.UUID {
	f.t.Helper()

	clientID := "client_" + uuid.NewString()
	if metadataURI != "" {
		clientID = metadataURI
	}
	id, err := f.queries.AdminInsertUserSessionClientFixture(ctx, repo.AdminInsertUserSessionClientFixtureParams{
		ClientID:            clientID,
		ClientName:          name,
		ClientIDMetadataUri: conv.ToPGTextEmpty(metadataURI),
		CreatedAt:           ago(createdAgo),
		UserSessionIssuerID: f.issuer,
	})
	require.NoError(f.t, err)
	return id
}

// session gives the client a session created and last used lastUsedAgo
// before now, whose refresh token expires refreshIn from now (negative for
// already expired). Its access token expired when it was last used.
func (f *staleClientFixture) session(ctx context.Context, client uuid.UUID, lastUsedAgo time.Duration, refreshIn time.Duration) uuid.UUID {
	f.t.Helper()
	return f.sessionWithAccess(ctx, client, lastUsedAgo, refreshIn, -lastUsedAgo)
}

// sessionWithAccess is session with its access token expiring accessIn from
// now.
func (f *staleClientFixture) sessionWithAccess(ctx context.Context, client uuid.UUID, lastUsedAgo, refreshIn, accessIn time.Duration) uuid.UUID {
	f.t.Helper()

	id, err := f.queries.AdminInsertUserSessionFixture(ctx, repo.AdminInsertUserSessionFixtureParams{
		UserSessionClientID: uuid.NullUUID{UUID: client, Valid: true},
		Jti:                 uuid.NewString(),
		RefreshExpiresAt:    ago(-refreshIn),
		ExpiresAt:           ago(-accessIn),
		UsedAt:              ago(lastUsedAgo),
		UserSessionIssuerID: f.issuer,
	})
	require.NoError(f.t, err)
	return id
}

func (f *staleClientFixture) consent(ctx context.Context, client uuid.UUID, consentedAgo time.Duration) {
	f.t.Helper()

	err := f.queries.AdminInsertUserSessionConsentFixture(ctx, repo.AdminInsertUserSessionConsentFixtureParams{
		UserSessionClientID: client,
		ConsentedAt:         ago(consentedAgo),
		UserSessionIssuerID: f.issuer,
	})
	require.NoError(f.t, err)
}

func (f *staleClientFixture) clientRevoked(ctx context.Context, id uuid.UUID) bool {
	f.t.Helper()

	deletedAt, err := f.queries.AdminGetUserSessionClientDeletedAtFixture(ctx, id)
	require.NoError(f.t, err)
	return deletedAt.Valid
}

func (f *staleClientFixture) sessionClosed(ctx context.Context, id uuid.UUID) bool {
	f.t.Helper()

	deletedAt, err := f.queries.AdminGetUserSessionDeletedAtFixture(ctx, id)
	require.NoError(f.t, err)
	return deletedAt.Valid
}

func (f *staleClientFixture) upstreamGrant(ctx context.Context, orgID string) uuid.UUID {
	f.t.Helper()

	id, err := f.queries.AdminInsertUpstreamGrantFixture(ctx, repo.AdminInsertUpstreamGrantFixtureParams{
		UserSessionIssuerID: f.issuer,
		OrganizationID:      conv.ToPGText(orgID),
		Slug:                "grant-" + uuid.NewString(),
	})
	require.NoError(f.t, err)
	return id
}

func (f *staleClientFixture) grantDeleted(ctx context.Context, id uuid.UUID) bool {
	f.t.Helper()

	deletedAt, err := f.queries.AdminGetRemoteSessionDeletedAtFixture(ctx, id)
	require.NoError(f.t, err)
	return deletedAt.Valid
}

func revokePreview(preview *gen.AdminStaleUserSessionClients) *gen.RevokeStaleUserSessionClientsPayload {
	return &gen.RevokeStaleUserSessionClientsPayload{AdminSessionToken: nil, Cutoff: preview.Cutoff, ExpectedCount: preview.Revocable, Fingerprint: preview.Fingerprint}
}

func (f *staleClientFixture) auditLogCount(ctx context.Context) int64 {
	f.t.Helper()

	n, err := f.queries.AdminCountAuditLogsFixture(ctx)
	require.NoError(f.t, err)
	return n
}

func staleOperatorContext(ctx context.Context) context.Context {
	return contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{OIDCSubject: "staff-subject", Name: "Staff Member"})
}

func TestStaleUserSessionClients_PreviewAndRevoke(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = staleOperatorContext(ctx)
	f := newStaleClientFixture(t, ctx, conn, "org_stale_clients")

	neverUsed := f.client(ctx, "never used", 60*day, "")
	usedLongAgo := f.client(ctx, "used long ago", 90*day, "")
	oldSession := f.session(ctx, usedLongAgo, 60*day, -50*day)
	usedRecently := f.client(ctx, "used recently", 90*day, "")
	f.session(ctx, usedRecently, 2*day, -1*day)
	consentedRecently := f.client(ctx, "consented recently", 90*day, "")
	f.consent(ctx, consentedRecently, 1*day)
	registeredRecently := f.client(ctx, "registered recently", 5*day, "")
	metadataDocument := f.client(ctx, "metadata document", 60*day, "https://client.example.test/metadata.json")
	liveRefresh := f.client(ctx, "live refresh", 60*day, "")
	f.session(ctx, liveRefresh, 60*day, 30*day)
	liveAccess := f.client(ctx, "live access", 60*day, "")
	f.sessionWithAccess(ctx, liveAccess, 60*day, -50*day, time.Hour)
	grant := f.upstreamGrant(ctx, "org_stale_clients")

	// A platform-wide client: its issuer belongs to no organization.
	globalIssuer, err := f.queries.AdminInsertUserSessionIssuerFixture(ctx, repo.AdminInsertUserSessionIssuerFixtureParams{
		OrganizationID: pgtype.Text{String: "", Valid: false},
		Slug:           "issuer-platform-global-" + uuid.NewString(),
	})
	require.NoError(t, err)
	global := (&staleClientFixture{t: t, queries: f.queries, issuer: globalIssuer}).client(ctx, "platform global", 60*day, "")

	preview, err := svc.GetStaleUserSessionClients(ctx, &gen.GetStaleUserSessionClientsPayload{IdleDays: 30})
	require.NoError(t, err)
	require.Equal(t, int64(3), preview.Revocable)
	require.Equal(t, int64(2), preview.NeverUsed)
	require.Equal(t, int64(1), preview.UsedBeforeCutoff)
	require.Equal(t, int64(0), preview.SkippedWorkload)
	require.Equal(t, int64(1), preview.SkippedMetadataDocument)
	require.Equal(t, int64(2), preview.SkippedLiveRefresh)
	require.Equal(t, int64(1), preview.OrganizationCount, "platform-wide clients are not an organization")
	require.Equal(t, int64(1), preview.PlatformGlobal)
	require.NotEmpty(t, preview.Fingerprint)
	require.Len(t, preview.Organizations, 2)
	require.Equal(t, "org_stale_clients", preview.Organizations[0].OrganizationID)
	require.Equal(t, int64(2), preview.Organizations[0].Revocable)
	require.Empty(t, preview.Organizations[1].OrganizationID)
	require.Equal(t, int64(1), preview.Organizations[1].Revocable)

	auditBefore := f.auditLogCount(ctx)

	res, err := svc.RevokeStaleUserSessionClients(ctx, revokePreview(preview))
	require.NoError(t, err)
	require.Equal(t, int64(3), res.RevokedClients)
	require.Equal(t, int64(1), res.ClosedSessions)
	require.False(t, f.grantDeleted(ctx, grant), "upstream grants belong to the person, whose other clients may still use them")

	require.True(t, f.clientRevoked(ctx, neverUsed))
	require.True(t, f.clientRevoked(ctx, global))
	require.True(t, f.clientRevoked(ctx, usedLongAgo))
	require.True(t, f.sessionClosed(ctx, oldSession), "the revoked client's session is closed, as a single client revoke does")
	for _, kept := range []uuid.UUID{usedRecently, consentedRecently, registeredRecently, metadataDocument, liveRefresh, liveAccess} {
		require.False(t, f.clientRevoked(ctx, kept), "client %s must not be revoked", kept)
	}

	require.Equal(t, auditBefore, f.auditLogCount(ctx), "a stale client revoke writes nothing to customer audit logs")

	again, err := svc.GetStaleUserSessionClients(ctx, &gen.GetStaleUserSessionClientsPayload{IdleDays: 30})
	require.NoError(t, err)
	require.Equal(t, int64(0), again.Revocable)
	require.Empty(t, again.Organizations)
}

func TestStaleUserSessionClients_RevokeRefusesWhenCountChanged(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = staleOperatorContext(ctx)
	f := newStaleClientFixture(t, ctx, conn, "org_stale_moved")
	first := f.client(ctx, "first", 60*day, "")
	second := f.client(ctx, "second", 60*day, "")

	preview, err := svc.GetStaleUserSessionClients(ctx, &gen.GetStaleUserSessionClientsPayload{IdleDays: 30})
	require.NoError(t, err)
	require.Equal(t, int64(2), preview.Revocable)

	// One of them is used after the preview was read.
	f.session(ctx, second, 0, 30*day)

	_, err = svc.RevokeStaleUserSessionClients(ctx, revokePreview(preview))
	requireOopsCode(t, err, oops.CodeConflict)
	require.False(t, f.clientRevoked(ctx, first), "a refused revoke changes nothing")
	require.False(t, f.clientRevoked(ctx, second))
}

func TestStaleUserSessionClients_RevokeRefusesADifferentSetOfTheSameSize(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = staleOperatorContext(ctx)
	f := newStaleClientFixture(t, ctx, conn, "org_stale_swapped")
	previewed := f.client(ctx, "previewed", 60*day, "")

	preview, err := svc.GetStaleUserSessionClients(ctx, &gen.GetStaleUserSessionClientsPayload{AdminSessionToken: nil, IdleDays: 30})
	require.NoError(t, err)
	require.Equal(t, int64(1), preview.Revocable)

	// After the preview, the previewed client is used and another stale one
	// appears, so the count is unchanged but the clients are not.
	f.session(ctx, previewed, 0, 30*day)
	other := f.client(ctx, "not previewed", 60*day, "")

	_, err = svc.RevokeStaleUserSessionClients(ctx, revokePreview(preview))
	requireOopsCode(t, err, oops.CodeConflict)
	require.False(t, f.clientRevoked(ctx, other), "a client the preview did not count is never revoked")
	require.False(t, f.clientRevoked(ctx, previewed))
}

func TestStaleUserSessionClients_RevokeWaitsForSessionIssuanceInFlight(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = staleOperatorContext(ctx)
	f := newStaleClientFixture(t, ctx, conn, "org_stale_issuing")
	client := f.client(ctx, "issuing", 60*day, "")

	preview, err := svc.GetStaleUserSessionClients(ctx, &gen.GetStaleUserSessionClientsPayload{AdminSessionToken: nil, IdleDays: 30})
	require.NoError(t, err)
	require.Equal(t, int64(1), preview.Revocable)

	// A session issuance in flight: it holds the client FOR SHARE and has
	// inserted a live session it has not committed yet.
	issuance, err := conn.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary only; it stands in for an issuance holding its lock, through generated SQLc methods.
	require.NoError(t, err)
	defer func() { _ = issuance.Rollback(context.WithoutCancel(ctx)) }()
	issuing := &staleClientFixture{t: t, queries: repo.New(issuance), issuer: f.issuer}
	require.NoError(t, issuing.queries.AdminLockUserSessionClientForShareFixture(ctx, client))
	session := issuing.session(ctx, client, 0, 30*day)

	revoked := make(chan error, 1)
	go func() {
		_, err := svc.RevokeStaleUserSessionClients(ctx, revokePreview(preview))
		revoked <- err
	}()

	require.Eventually(t, func() bool {
		waits, err := f.queries.AdminCountLockWaitsFixture(ctx)
		return err == nil && waits > 0
	}, 10*time.Second, 20*time.Millisecond, "the revoke waits for the issuance's lock")
	require.NoError(t, issuance.Commit(ctx))

	select {
	case err := <-revoked:
		requireOopsCode(t, err, oops.CodeConflict)
	case <-time.After(10 * time.Second):
		t.Fatal("the revoke did not finish after the issuance committed")
	}
	require.False(t, f.clientRevoked(ctx, client))
	require.False(t, f.sessionClosed(ctx, session), "the newly issued session stays open")
}

func TestStaleUserSessionClients_RejectsBadInput(t *testing.T) {
	t.Parallel()

	ctx, svc, _ := newTestAdminService(t)
	ctx = staleOperatorContext(ctx)

	_, err := svc.GetStaleUserSessionClients(ctx, &gen.GetStaleUserSessionClientsPayload{IdleDays: 7})
	requireOopsCode(t, err, oops.CodeBadRequest)

	tooRecent := time.Now().UTC().Add(-7 * day).Format(time.RFC3339)
	_, err = svc.RevokeStaleUserSessionClients(ctx, &gen.RevokeStaleUserSessionClientsPayload{Cutoff: tooRecent, ExpectedCount: 1, Fingerprint: "x"})
	requireOopsCode(t, err, oops.CodeBadRequest)

	_, err = svc.RevokeStaleUserSessionClients(ctx, &gen.RevokeStaleUserSessionClientsPayload{Cutoff: "not a time", ExpectedCount: 1, Fingerprint: "x"})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestStaleUserSessionClients_RevokeRequiresOperator(t *testing.T) {
	t.Parallel()

	ctx, svc, _ := newTestAdminService(t)
	cutoff := time.Now().UTC().Add(-60 * day).Format(time.RFC3339)

	_, err := svc.RevokeStaleUserSessionClients(ctx, &gen.RevokeStaleUserSessionClientsPayload{Cutoff: cutoff, ExpectedCount: 1, Fingerprint: "x"})
	requireOopsCode(t, err, oops.CodeUnauthorized)
}
