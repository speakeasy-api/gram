package mcp_test

import (
	"context"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// lapsedConsentGrant stores a grant for client whose access token lapsed with nothing to renew it.
func lapsedConsentGrant(t *testing.T, ctx context.Context, fx consentActionFixture, client uuid.UUID, accessExpiredAt time.Time) uuid.UUID {
	t.Helper()
	accessEncrypted := sealSessionToken(t, ctx, fx.ti.conn, client, upstreamtokens.RemoteSessionAccessToken, "lapsed-token")
	row, err := remotesessions_repo.New(fx.ti.conn).UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               fx.subject,
		UserSessionIssuerID:      fx.shared,
		RemoteSessionClientID:    client,
		AccessTokenOrgEncrypted:  accessEncrypted,
		AuthorizationExpiresAt:   pgtype.Timestamptz{},
		RefreshTokenOrgEncrypted: pgtype.Text{},
		RefreshExpiresAt:         pgtype.Timestamptz{},
		AccessExpiresAt:          conv.ToPGTimestamptz(accessExpiredAt),
		Scopes:                   []string{},
		Resource:                 conv.ToPGTextEmpty(consentChainedUpstream),
	})
	require.NoError(t, err)
	authorizeConsentGrantAt(t, ctx, fx, row.ID, accessExpiredAt.Add(-time.Hour))
	return row.ID
}

func stampConsentGrantEnded(t *testing.T, ctx context.Context, fx consentActionFixture, sessionID uuid.UUID, reason remotesessions.EndedReason, at time.Time) {
	t.Helper()
	_, err := remotesessions_repo.New(fx.ti.conn).SetRemoteSessionEndedFixture(ctx, remotesessions_repo.SetRemoteSessionEndedFixtureParams{
		EndedReason: string(reason), EndedAt: conv.ToPGTimestamptz(at), ID: sessionID, ProjectID: uuid.NullUUID{UUID: fx.projectID, Valid: true},
	})
	require.NoError(t, err)
}

func authorizeConsentGrantAt(t *testing.T, ctx context.Context, fx consentActionFixture, sessionID uuid.UUID, at time.Time) {
	t.Helper()
	require.NoError(t, remotesessions_repo.New(fx.ti.conn).SetRemoteSessionLifetimeFixture(ctx, remotesessions_repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: conv.ToPGTimestamptz(at), LastUsedAt: pgtype.Timestamptz{}, ID: sessionID, ProjectID: uuid.NullUUID{UUID: fx.projectID, Valid: true},
	}))
}

func removeConsentGrants(t *testing.T, ctx context.Context, fx consentActionFixture, client uuid.UUID, reason remotesessions.EndedReason) {
	t.Helper()
	_, err := remotesessions_repo.New(fx.ti.conn).SoftDeleteRemoteSessionsByClientID(ctx, remotesessions_repo.SoftDeleteRemoteSessionsByClientIDParams{
		EndedReason: string(reason), RemoteSessionClientID: client,
	})
	require.NoError(t, err)
}

// Each card says why it can't be used, from what is stored, and never a reason
// that belongs to a grant since replaced.
func TestConsentCards_SayWhyAConnectionEnded(t *testing.T) {
	t.Parallel()

	now := time.Now()
	day := func(at time.Time) string {
		if at.UTC().Year() != now.UTC().Year() {
			return at.UTC().Format("2 Jan 2006")
		}
		return at.UTC().Format("2 Jan")
	}
	lapsed := now.Add(-3 * time.Hour)
	ended := now.Add(-2 * time.Hour)

	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, ctx context.Context, fx consentActionFixture)
		status  string
		want    string
		absent  []string
	}{
		{
			name: "renewal refused",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				id := lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
				stampConsentGrantEnded(t, ctx, fx, id, remotesessions.EndedReasonRenewalRefused, ended)
			},
			status: ">Expired</span>",
			want:   "stopped renewing this connection on " + day(ended) + ".",
		},
		{
			name: "unused past the idle limit",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				require.NoError(t, remotesessions_repo.New(fx.ti.conn).SetRemoteSessionClientLifetimeFixture(ctx, remotesessions_repo.SetRemoteSessionClientLifetimeFixtureParams{
					SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 3600, Valid: true}, SessionMaximumDurationSeconds: pgtype.Int4{},
					ID: fx.clientA, ProjectID: uuid.NullUUID{UUID: fx.projectID, Valid: true},
				}))
				lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
			},
			status: ">Expired</span>",
			want:   "It wasn't used for 1 hour, so it ended on " + day(lapsed) + ".",
		},
		{
			name: "registration rejected",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				id := lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
				stampConsentGrantEnded(t, ctx, fx, id, remotesessions.EndedReasonRegistrationRejected, ended)
			},
			status: ">Expired</span>",
			want:   "stopped accepting this connection on " + day(ended) + ".",
		},
		{
			name: "no recorded reason",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
			},
			status: ">Expired</span>",
			want:   "Its sign-in ended on " + day(lapsed) + " and can't be renewed.",
		},
		{
			name: "reason older than the latest authorization",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				id := lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
				stampConsentGrantEnded(t, ctx, fx, id, remotesessions.EndedReasonRenewalRefused, now.Add(-48*time.Hour))
				authorizeConsentGrantAt(t, ctx, fx, id, now.Add(-24*time.Hour))
			},
			status: ">Expired</span>",
			want:   "Its sign-in ended on " + day(lapsed) + " and can't be renewed.",
			absent: []string{"stopped renewing"},
		},
		{
			name: "authorization deadline",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				expireConsentGrant(t, ctx, fx.ti, fx.shared, fx.clientA, fx.subject, consentChainedUpstream)
			},
			status: ">Expired</span>",
			want:   "set this connection to end on ",
		},
		{
			name: "removed by an administrator",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
				removeConsentGrants(t, ctx, fx, fx.clientA, remotesessions.EndedReasonRevokedByAdmin)
			},
			status: ">Not connected</span",
			want:   "Your last connection ended on ",
			absent: []string{"admin", "revoked"},
		},
		{
			name: "disconnected",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
				removeConsentGrants(t, ctx, fx, fx.clientA, remotesessions.EndedReasonDisconnected)
			},
			status: ">Not connected</span",
			want:   "Your last connection ended on ",
		},
		{
			name: "removed days after its renewal was refused",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				id := lapsedConsentGrant(t, ctx, fx, fx.clientA, now.Add(-72*time.Hour))
				stampConsentGrantEnded(t, ctx, fx, id, remotesessions.EndedReasonRenewalRefused, now.Add(-50*time.Hour))
				removeConsentGrants(t, ctx, fx, fx.clientA, remotesessions.EndedReasonDisconnected)
			},
			status: ">Not connected</span",
			want:   "Your last connection ended on ",
		},
		{
			name: "removed with no recorded reason",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
				removeConsentGrants(t, ctx, fx, fx.clientA, "")
			},
			status: ">Not connected</span",
			want:   "Your last connection ended on ",
		},
		{
			name: "removed, then connected again",
			arrange: func(t *testing.T, ctx context.Context, fx consentActionFixture) {
				t.Helper()
				lapsedConsentGrant(t, ctx, fx, fx.clientA, lapsed)
				removeConsentGrants(t, ctx, fx, fx.clientA, remotesessions.EndedReasonRegistrationChanged)
				insertQualifiedRemoteSessionToken(t, ctx, fx.ti, fx.shared, fx.clientA, fx.subject, "token-a", consentChainedUpstream)
			},
			status: "Service connected",
			want:   "",
			absent: []string{"Your last connection ended", "data-card-reason"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, fx := seedTwoClientConsentEndpoint(t, "reason-"+uuid.NewString()[:8])
			seedPrincipalMCPConnectGrant(t, ctx, fx.ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, fx.subject.ID), fx.endpoint.McpServerID.UUID)
			for _, id := range []uuid.UUID{fx.clientA, fx.clientB} {
				seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, id, "remote_session")
			}
			tc.arrange(t, ctx, fx)

			code, page, _ := render(t, fx)
			require.Equal(t, http.StatusOK, code, page)
			card := cardHTML(t, page, fx.clientA)
			require.Contains(t, card, tc.status)
			if tc.want != "" {
				require.Contains(t, normalizeSpaces(textOf(card)), tc.want)
				require.Contains(t, card, "data-card-reason")
			}
			if strings.HasSuffix(tc.want, " on ") {
				// Dated by this run: today in UTC, or yesterday when the run crossed midnight.
				text := normalizeSpaces(textOf(card))
				recent := strings.Contains(text, tc.want+day(time.Now())+".") || strings.Contains(text, tc.want+day(time.Now().Add(-10*time.Minute))+".")
				require.True(t, recent, "%s is dated today: %s", tc.want, text)
			}
			for _, absent := range tc.absent {
				require.NotContains(t, card, absent)
			}
			// The other card was never connected: nothing to explain.
			require.NotContains(t, cardHTML(t, page, fx.clientB), "data-card-reason")
		})
	}
}

// cardHTML is the markup of client's card on page.
func cardHTML(t *testing.T, page string, client uuid.UUID) string {
	t.Helper()
	start := strings.Index(page, `data-remote-client="`+client.String()+`"`)
	require.GreaterOrEqual(t, start, 0, "card for %s", client)
	card := page[start:]
	if end := strings.Index(card[1:], "data-remote-client="); end >= 0 {
		card = card[:end+1]
	}
	if end := strings.Index(card, "</ul>"); end >= 0 {
		card = card[:end]
	}
	return card
}

var markupTag = regexp.MustCompile(`<[^>]*>`)

// textOf is markup's visible text.
func textOf(markup string) string {
	return html.UnescapeString(markupTag.ReplaceAllString(markup, ""))
}
