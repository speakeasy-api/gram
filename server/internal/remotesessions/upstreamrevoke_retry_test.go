package remotesessions_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// keyOutageRevocation is a removed grant whose tokens only the organization's
// key opens, revoked while that key was suspended.
type keyOutageRevocation struct {
	q              *repo.Queries
	spy            *revocationSpy
	encryption     *orgencryptiontest.Fixture
	organizationID string
	sessionID      uuid.UUID
	clientID       uuid.UUID
	userIssuerID   uuid.UUID
	subject        urn.SessionSubject
	creds          remotesessions.RevokedCredentials
	revoker        *remotesessions.UpstreamRevoker
}

func newKeyOutageRevocation(t *testing.T, slug string) (context.Context, keyOutageRevocation) {
	t.Helper()

	ctx, ti := newTestService(t)
	spy := &revocationSpy{}
	upstream := newRevocationUpstream(t, spy)
	fx := seedRevocableSession(t, ctx, ti, slug, upstream.URL+"/revoke", "s3cret", true)

	enc := testenv.NewEncryptionClient(t)
	fixture := orgencryptiontest.New(t, ti.conn)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	tokens := upstreamtokens.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), enc, fixture.Service, transitions), enc)
	_, err := transitions.Enroll(ctx, fx.organizationID, orgencryption.UseCaseOAuthSessionTokens, orgencryption.SystemActor())
	require.NoError(t, err)

	sealed, err := tokens.SetRemoteSession(ctx, ti.conn, fx.sessionID, conv.ToPGText(fx.organizationID), upstreamtokens.RemoteSessionTokens{AccessToken: "org-access", RefreshToken: "org-refresh", KeepRefreshToken: false})
	require.NoError(t, err)

	q := repo.New(ti.conn)
	require.NoError(t, q.SoftDeleteRemoteSessionFixture(ctx, fx.sessionID))

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	revoker := remotesessions.NewUpstreamRevoker(testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), ti.conn, enc, clientsecretstest.New(t, ti.conn, enc), tokens, policy, nil)

	// Only the organization-key copies, as a finalized organization stores them.
	creds := remotesessions.RevokedCredentials{
		RemoteSessionID:       fx.sessionID,
		RemoteSessionClientID: fx.clientID,
		OrganizationID:        sealed.OrganizationID,
		AccessToken:           upstreamtokens.Stored(pgtype.Text{String: "", Valid: false}, sealed.AccessTokenOrgEncrypted),
		RefreshToken:          upstreamtokens.Stored(pgtype.Text{String: "", Valid: false}, sealed.RefreshTokenOrgEncrypted),
	}

	require.NoError(t, fixture.Provisioner.Suspend(ctx, fx.organizationID, "customer disabled the key", orgencryption.SystemActor()))
	revoker.RevokeDetached(ctx, creds)

	return ctx, keyOutageRevocation{
		q:              q,
		spy:            spy,
		encryption:     fixture,
		organizationID: fx.organizationID,
		sessionID:      fx.sessionID,
		clientID:       fx.clientID,
		userIssuerID:   fx.userIssuerID,
		subject:        fx.subject,
		creds:          creds,
		revoker:        revoker,
	}
}

func (k keyOutageRevocation) retryAt(t *testing.T, ctx context.Context) pgtype.Timestamptz {
	t.Helper()

	retryAt, err := k.q.GetRemoteSessionRevocationRetryAtFixture(ctx, k.sessionID)
	require.NoError(t, err)
	return retryAt
}

func TestRevocationBlockedByOrganizationKeySchedulesRetry(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-scheduled")

	calls, _, _ := k.spy.snapshot()
	require.Zero(t, calls, "a token the key cannot open is never sent")
	retryAt := k.retryAt(t, ctx)
	require.True(t, retryAt.Valid, "the blocked revocation is scheduled for a retry")
	require.True(t, retryAt.Time.After(time.Now()), "the retry waits for the key to recover")
}

func TestRetryFailedRevocationsRevokesOnceTheKeyWorks(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-resumed")
	require.NoError(t, k.encryption.Provisioner.Resume(ctx, k.organizationID, orgencryption.SystemActor()))
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, claimed)

	calls, form, _ := k.spy.snapshot()
	require.Equal(t, 1, calls)
	require.Equal(t, "org-refresh", form.Get("token"), "the retry sends the refresh token the key now opens")
	require.False(t, k.retryAt(t, ctx).Valid, "a retry that reached the provider ends the retries")
}

func TestRetryFailedRevocationsWaitsForSuspendedOrganization(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-suspended")
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Zero(t, claimed, "a suspended organization's grants wait for the health check to resume it")

	calls, _, _ := k.spy.snapshot()
	require.Zero(t, calls)
	require.True(t, k.retryAt(t, ctx).Valid, "the retry stays pending")
}

func TestRetryFailedRevocationsAbandonsExpiredGrant(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-expired")
	require.NoError(t, k.q.ExpireRemoteSessionRefreshTokenFixture(ctx, k.sessionID))
	require.NoError(t, k.q.ExpireRemoteSessionAccessTokenFixture(ctx, k.sessionID))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Zero(t, claimed)

	calls, _, _ := k.spy.snapshot()
	require.Zero(t, calls)
	require.False(t, k.retryAt(t, ctx).Valid, "a grant that expired upstream has nothing left to revoke, whatever the key's state")
}

func TestRetryFailedRevocationsSendsTheAccessTokenOnceTheRefreshTokenExpired(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-access-only")
	require.NoError(t, k.q.ExpireRemoteSessionRefreshTokenFixture(ctx, k.sessionID))
	require.NoError(t, k.encryption.Provisioner.Resume(ctx, k.organizationID, orgencryption.SystemActor()))
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, claimed)

	calls, form, _ := k.spy.snapshot()
	require.Equal(t, 1, calls)
	require.Equal(t, "org-access", form.Get("token"), "the access token still works and is the one left to revoke")
	require.Equal(t, "access_token", form.Get("token_type_hint"))
}

func TestRetryFailedRevocationsAbandonsGrantWhoseSubjectReconnected(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-reconnected")
	require.NoError(t, k.encryption.Provisioner.Resume(ctx, k.organizationID, orgencryption.SystemActor()))
	_, err := k.q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:            k.subject,
		UserSessionIssuerID:   k.userIssuerID,
		RemoteSessionClientID: k.clientID,
		AccessTokenEncrypted:  "reconnected-access",
		AccessExpiresAt:       conv.ToPGTimestamptz(time.Now().Add(time.Hour)),
		RefreshTokenEncrypted: pgtype.Text{String: "", Valid: false},
		RefreshExpiresAt:      pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		Scopes:                []string{},
		Resource:              pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Zero(t, claimed)

	calls, _, _ := k.spy.snapshot()
	require.Zero(t, calls, "revoking the old grant could end the new connection")
	require.False(t, k.retryAt(t, ctx).Valid)
}

func TestRetryFailedRevocationsRechecksForReconnectBeforeSending(t *testing.T) {
	t.Parallel()

	// One more grant than a pass sends at once, so one waits for a free slot.
	const concurrency = 8

	ctx, ti := newTestService(t)
	arrived := make(chan struct{}, concurrency+1)
	release := make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(releaseAll)

	_, fixtures := seedRevocableClient(t, ctx, ti, "retry-recheck", upstream.URL+"/revoke", concurrency+1)
	q := repo.New(ti.conn)
	ids := make([]uuid.UUID, 0, len(fixtures))
	for _, fx := range fixtures {
		require.NoError(t, q.SoftDeleteRemoteSessionFixture(ctx, fx.sessionID))
		ids = append(ids, fx.sessionID)
	}
	require.NoError(t, q.ScheduleRemoteSessionRevocationRetries(ctx, repo.ScheduleRemoteSessionRevocationRetriesParams{DelaySeconds: 0, Ids: ids}))

	revoker := newRetryingRevoker(t, ti)
	type result struct {
		claimed int
		err     error
	}
	done := make(chan result, 1)
	go func() {
		claimed, err := revoker.RetryFailedRevocations(ctx)
		done <- result{claimed: claimed, err: err}
	}()

	for range concurrency {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the pass did not fill its slots")
		}
	}

	// Everyone connects again, including the person whose grant still waits.
	for _, fx := range fixtures {
		_, err := q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
			SubjectUrn:            fx.subject,
			UserSessionIssuerID:   fx.userIssuerID,
			RemoteSessionClientID: fx.clientID,
			AccessTokenEncrypted:  "reconnected-access",
			AccessExpiresAt:       conv.ToPGTimestamptz(time.Now().Add(time.Hour)),
			RefreshTokenEncrypted: pgtype.Text{String: "", Valid: false},
			RefreshExpiresAt:      pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
			Scopes:                []string{},
			Resource:              pgtype.Text{String: "", Valid: false},
		})
		require.NoError(t, err)
	}
	releaseAll()

	got := <-done
	require.NoError(t, got.err)
	require.Equal(t, concurrency+1, got.claimed)
	require.Empty(t, arrived, "the waiting grant is not sent once its subject connected again")
	for _, id := range ids {
		retryAt, err := q.GetRemoteSessionRevocationRetryAtFixture(ctx, id)
		require.NoError(t, err)
		require.False(t, retryAt.Valid)
	}
}

func TestRetryFailedRevocationsNeverSendsTokenToReplacementProvider(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-issuer-moved")
	require.NoError(t, k.encryption.Provisioner.Resume(ctx, k.organizationID, orgencryption.SystemActor()))

	client, err := k.q.GetRemoteSessionClientRevocationTargetByID(ctx, k.clientID)
	require.NoError(t, err)
	replacementSpy := &revocationSpy{}
	replacement := newRevocationUpstream(t, replacementSpy)
	require.NoError(t, k.q.MoveRemoteSessionIssuerRevocationEndpointFixture(ctx, repo.MoveRemoteSessionIssuerRevocationEndpointFixtureParams{
		RevocationEndpoint: replacement.URL + "/revoke",
		ID:                 client.RemoteSessionIssuerID,
	}))
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, claimed)

	calls, _, _ := replacementSpy.snapshot()
	require.Zero(t, calls, "the endpoint may belong to another provider")
	calls, _, _ = k.spy.snapshot()
	require.Zero(t, calls)
	require.False(t, k.retryAt(t, ctx).Valid, "the retry is given up")
}

func TestRetryFailedRevocationsStopsWhenTheClientChanged(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-client-changed")
	require.NoError(t, k.encryption.Provisioner.Resume(ctx, k.organizationID, orgencryption.SystemActor()))
	require.NoError(t, k.q.TouchRemoteSessionClientFixture(ctx, k.clientID))
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, claimed)

	calls, _, _ := k.spy.snapshot()
	require.Zero(t, calls, "the client may have moved to another issuer")
	require.False(t, k.retryAt(t, ctx).Valid)
}

func TestFinishRevocationRetryIgnoresOutlivedLease(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-stale-lease")
	require.NoError(t, k.encryption.Provisioner.Resume(ctx, k.organizationID, orgencryption.SystemActor()))

	params := repo.ClaimDueRemoteSessionRevocationRetriesParams{LeaseSeconds: time.Hour.Seconds(), BatchSize: remotesessions.RevokeRetryBatchSize}
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))
	stale, err := k.q.ClaimDueRemoteSessionRevocationRetries(ctx, params)
	require.NoError(t, err)
	require.Len(t, stale, 1)

	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))
	current, err := k.q.ClaimDueRemoteSessionRevocationRetries(ctx, params)
	require.NoError(t, err)
	require.Len(t, current, 1)

	finish := repo.FinishRemoteSessionRevocationRetryParams{Retry: false, DelaySeconds: 0, ID: k.sessionID, Lease: stale[0].RevocationRetryAt}
	require.NoError(t, k.q.FinishRemoteSessionRevocationRetry(ctx, finish))
	require.Equal(t, current[0].RevocationRetryAt, k.retryAt(t, ctx), "the newer lease stands")

	finish.Lease = current[0].RevocationRetryAt
	require.NoError(t, k.q.FinishRemoteSessionRevocationRetry(ctx, finish))
	require.False(t, k.retryAt(t, ctx).Valid)

	finish.Retry = true
	require.NoError(t, k.q.FinishRemoteSessionRevocationRetry(ctx, finish))
	require.False(t, k.retryAt(t, ctx).Valid, "finished work is not requeued")
}

func TestRevocationIssuedToEarlierClientCredentialsIsNotRetried(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-issued-to")
	require.NoError(t, k.q.ClearRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	k.revoker.RevokeAllIssuedToDetached(ctx, []remotesessions.RevokedCredentials{k.creds}, remotesessions.IssuingClientAuth{
		ClientID:                        "earlier-client",
		ClientSecretEncrypted:           pgtype.Text{String: "", Valid: false},
		ClientSecretOrgEncrypted:        pgtype.Text{String: "", Valid: false},
		TokenEndpointAuthMethod:         conv.ToPGText("none"),
		TokenEndpointAuthAudienceFormat: pgtype.Text{String: "", Valid: false},
		JsonWebKeySetID:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})

	calls, _, _ := k.spy.snapshot()
	require.Zero(t, calls)
	require.False(t, k.retryAt(t, ctx).Valid, "the earlier credentials exist only in memory, so a retry would authenticate as the wrong client")
}

func TestRetryFailedRevocationsAbandonsGrantPastTheRetryWindow(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-window")
	require.NoError(t, k.q.BackdateRemoteSessionRemovalFixture(ctx, repo.BackdateRemoteSessionRemovalFixtureParams{Days: 91, ID: k.sessionID}))

	claimed, err := k.revoker.RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Zero(t, claimed)
	require.False(t, k.retryAt(t, ctx).Valid, "a grant with no stored expiry is retried for 90 days at most")
}

func TestRevokeAllDetachedSchedulesRetryForBlockedRevocations(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-bulk")
	require.NoError(t, k.q.ClearRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	k.revoker.RevokeAllDetached(ctx, []remotesessions.RevokedCredentials{k.creds})

	require.True(t, k.retryAt(t, ctx).Valid, "a bulk removal schedules the same retry as a single one")
}

func TestScheduleRevocationRetryLeavesLiveGrantAlone(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	fx := seedRevocableSession(t, ctx, ti, "retry-live", "https://idp.example.com/revoke", "s3cret", true)
	q := repo.New(ti.conn)

	require.NoError(t, q.ScheduleRemoteSessionRevocationRetries(ctx, repo.ScheduleRemoteSessionRevocationRetriesParams{DelaySeconds: 0, Ids: []uuid.UUID{fx.sessionID}}))

	retryAt, err := q.GetRemoteSessionRevocationRetryAtFixture(ctx, fx.sessionID)
	require.NoError(t, err)
	require.False(t, retryAt.Valid, "a live grant is in use and is never revoked")
}

func TestClaimDueRevocationRetriesLeasesClaimedGrants(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-lease")
	require.NoError(t, k.encryption.Provisioner.Resume(ctx, k.organizationID, orgencryption.SystemActor()))
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	params := repo.ClaimDueRemoteSessionRevocationRetriesParams{LeaseSeconds: time.Hour.Seconds(), BatchSize: remotesessions.RevokeRetryBatchSize}
	first, err := k.q.ClaimDueRemoteSessionRevocationRetries(ctx, params)
	require.NoError(t, err)
	require.Len(t, first, 1)

	second, err := k.q.ClaimDueRemoteSessionRevocationRetries(ctx, params)
	require.NoError(t, err)
	require.Empty(t, second, "a claimed grant waits out its lease")

	// A pass that died leaves the lease to run out.
	require.NoError(t, k.q.DueRemoteSessionRevocationRetryFixture(ctx, k.sessionID))
	third, err := k.q.ClaimDueRemoteSessionRevocationRetries(ctx, params)
	require.NoError(t, err)
	require.Len(t, third, 1, "an expired lease releases the grant")
}

func TestRevocationIssuedToUnchangedClientCredentialsIsRetried(t *testing.T) {
	t.Parallel()

	ctx, k := newKeyOutageRevocation(t, "retry-issued-to-unchanged")
	require.NoError(t, k.q.ClearRemoteSessionRevocationRetryFixture(ctx, k.sessionID))

	client, err := k.q.GetRemoteSessionClientRevocationTargetByID(ctx, k.clientID)
	require.NoError(t, err)

	// An edit that changed only session limits revokes with credentials
	// identical to the client as stored, so a retry authenticates correctly.
	k.revoker.RevokeAllIssuedToDetached(ctx, []remotesessions.RevokedCredentials{k.creds}, remotesessions.IssuingClientAuth{
		ClientID:                        client.ExternalClientID,
		ClientSecretEncrypted:           client.ClientSecretEncrypted,
		ClientSecretOrgEncrypted:        client.ClientSecretOrgEncrypted,
		TokenEndpointAuthMethod:         client.TokenEndpointAuthMethod,
		TokenEndpointAuthAudienceFormat: client.TokenEndpointAuthAudienceFormat,
		JsonWebKeySetID:                 client.JsonWebKeySetID,
	})

	require.True(t, k.retryAt(t, ctx).Valid)
}

// newRetryingRevoker builds a revoker over the test database for driving
// retry passes directly.
func newRetryingRevoker(t *testing.T, ti *testInstance) *remotesessions.UpstreamRevoker {
	t.Helper()

	enc := testenv.NewEncryptionClient(t)
	fixture := orgencryptiontest.New(t, ti.conn)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	tokens := upstreamtokens.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), enc, fixture.Service, transitions), enc)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)

	return remotesessions.NewUpstreamRevoker(testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), ti.conn, enc, clientsecretstest.New(t, ti.conn, enc), tokens, policy, nil)
}

func TestRevocationProviderFailureSchedulesRetry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		retry  bool
	}{
		{name: "service unavailable", status: http.StatusServiceUnavailable, retry: true},
		{name: "too many requests", status: http.StatusTooManyRequests, retry: true},
		{name: "internal server error", status: http.StatusInternalServerError, retry: false},
		{name: "invalid client", status: http.StatusUnauthorized, retry: false},
		{name: "bad request", status: http.StatusBadRequest, retry: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestService(t)
			spy := &revocationSpy{status: tc.status}
			upstream := newRevocationUpstream(t, spy)
			fx := seedRevocableSession(t, ctx, ti, "retry-status", upstream.URL+"/revoke", "s3cret", true)

			require.NoError(t, ti.service.RevokeRemoteSession(ctx, &gen.RevokeRemoteSessionPayload{ID: fx.sessionID.String()}))

			retryAt, err := repo.New(ti.conn).GetRemoteSessionRevocationRetryAtFixture(ctx, fx.sessionID)
			require.NoError(t, err)
			require.Equal(t, tc.retry, retryAt.Valid)
		})
	}
}

func TestRevocationUnreachableProviderSchedulesRetry(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	fx := seedRevocableSession(t, ctx, ti, "retry-unreachable", deadURL+"/revoke", "s3cret", true)

	require.NoError(t, ti.service.RevokeRemoteSession(ctx, &gen.RevokeRemoteSessionPayload{ID: fx.sessionID.String()}))

	retryAt, err := repo.New(ti.conn).GetRemoteSessionRevocationRetryAtFixture(ctx, fx.sessionID)
	require.NoError(t, err)
	require.True(t, retryAt.Valid)
}

func TestRetryFailedRevocationsRevokesOnceTheProviderRecovers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	spy := &revocationSpy{status: http.StatusServiceUnavailable}
	upstream := newRevocationUpstream(t, spy)
	fx := seedRevocableSession(t, ctx, ti, "retry-recovered", upstream.URL+"/revoke", "s3cret", true)
	q := repo.New(ti.conn)

	require.NoError(t, ti.service.RevokeRemoteSession(ctx, &gen.RevokeRemoteSessionPayload{ID: fx.sessionID.String()}))
	firstCalls, _, _ := spy.snapshot()

	spy.mu.Lock()
	spy.status = 0
	spy.mu.Unlock()
	require.NoError(t, q.DueRemoteSessionRevocationRetryFixture(ctx, fx.sessionID))

	claimed, err := newRetryingRevoker(t, ti).RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, claimed)

	calls, _, _ := spy.snapshot()
	require.Equal(t, firstCalls, calls-1, "the retry sends the revocation once more")
	retryAt, err := q.GetRemoteSessionRevocationRetryAtFixture(ctx, fx.sessionID)
	require.NoError(t, err)
	require.False(t, retryAt.Valid, "a revoked grant is not retried again")
}

func TestRetryFailedRevocationsReschedulesWhileTheProviderIsDown(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	spy := &revocationSpy{status: http.StatusServiceUnavailable}
	upstream := newRevocationUpstream(t, spy)
	fx := seedRevocableSession(t, ctx, ti, "retry-still-down", upstream.URL+"/revoke", "s3cret", true)
	q := repo.New(ti.conn)

	require.NoError(t, ti.service.RevokeRemoteSession(ctx, &gen.RevokeRemoteSessionPayload{ID: fx.sessionID.String()}))
	require.NoError(t, q.DueRemoteSessionRevocationRetryFixture(ctx, fx.sessionID))

	claimed, err := newRetryingRevoker(t, ti).RetryFailedRevocations(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, claimed)

	retryAt, err := q.GetRemoteSessionRevocationRetryAtFixture(ctx, fx.sessionID)
	require.NoError(t, err)
	require.True(t, retryAt.Valid)
	require.True(t, retryAt.Time.After(time.Now()), "another 503 schedules the next attempt")
}
