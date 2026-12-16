// The consent page offers a reconnect only when it would add an identity.

package mcp_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
)

const consentIdentityCopy = "Reconnect to add account details"

// grantScoped writes a live session for the fixture subject on clientID that
// carries the given scopes and no resource.
func grantScoped(t *testing.T, ctx context.Context, fx consentActionFixture, clientID uuid.UUID, scopes []string) {
	t.Helper()
	grantScopedTo(t, ctx, fx, clientID, scopes, "")
}

// grantScopedTo writes a live session for the fixture subject on clientID
// that carries the given scopes, qualified to resource when not empty.
func grantScopedTo(t *testing.T, ctx context.Context, fx consentActionFixture, clientID uuid.UUID, scopes []string, resource string) {
	t.Helper()
	encrypted := sealSessionToken(t, ctx, fx.ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "token-"+clientID.String())
	_, err := remotesessions_repo.New(fx.ti.conn).UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               fx.subject,
		UserSessionIssuerID:      fx.shared,
		RemoteSessionClientID:    clientID,
		AccessTokenOrgEncrypted:  encrypted,
		AccessExpiresAt:          pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		RefreshTokenOrgEncrypted: pgtype.Text{String: "", Valid: false},
		AuthorizationExpiresAt:   pgtype.Timestamptz{Valid: false},
		RefreshExpiresAt:         pgtype.Timestamptz{Valid: false},
		Scopes:                   scopes,
		Resource:                 conv.ToPGTextEmpty(resource),
		AutoRefresh:              true,
	})
	require.NoError(t, err)
}

// advertise sets the issuer's scopes_supported.
func advertise(t *testing.T, ctx context.Context, fx consentActionFixture, issuerID uuid.UUID, scopes []string) {
	t.Helper()
	_, err := remotesessions_repo.New(fx.ti.conn).UpdateRemoteSessionIssuer(ctx, remotesessions_repo.UpdateRemoteSessionIssuerParams{
		ScopesSupported: scopes,
		ID:              issuerID,
		ProjectID:       conv.ToNullUUID(fx.projectID),
	})
	require.NoError(t, err)
}

func expectIdentityHint(t *testing.T, fx consentActionFixture, shown bool) {
	t.Helper()
	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Contains(t, html, "1 of 1 connected", "the grant stays connected either way")
	if shown {
		require.Contains(t, html, consentIdentityCopy)
		require.Contains(t, html, "> Reconnect </button>")
	} else {
		require.NotContains(t, html, consentIdentityCopy)
		require.NotContains(t, html, "> Reconnect </button>")
	}
}

func TestServeConsent_OffersIdentityReconnectOnlyWhenOpenIDWouldBeRequested(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, "identity-hint")
	fx = focusTypedConsentTunnel(t, ctx, fx, metaID, clientID, issuerID, "identity-hint-member")

	// The issuer advertises nothing yet, so a reconnect would not add openid.
	grantScoped(t, ctx, fx, clientID, []string{"read"})
	markVerified(t, ctx, fx, clientID)
	expectIdentityHint(t, fx, false)

	// Discovery now shows openid: the same grant is worth reconnecting.
	advertise(t, ctx, fx, issuerID, []string{"read", "openid"})
	expectIdentityHint(t, fx, true)

	// A grant that already carries openid has nothing to gain.
	grantScoped(t, ctx, fx, clientID, []string{"read", "openid"})
	markVerified(t, ctx, fx, clientID)
	expectIdentityHint(t, fx, false)
}

func TestServeConsent_NoIdentityReconnectWhenOverrideOmitsOpenID(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, "identity-override")
	fx = focusTypedConsentTunnel(t, ctx, fx, metaID, clientID, issuerID, "identity-override-member")

	advertise(t, ctx, fx, issuerID, []string{"read", "openid"})
	_, err := remotesessions_repo.New(fx.ti.conn).UpdateRemoteSessionIssuer(ctx, remotesessions_repo.UpdateRemoteSessionIssuerParams{
		ScopeOverride: []string{"read"},
		ID:            issuerID,
		ProjectID:     conv.ToNullUUID(fx.projectID),
	})
	require.NoError(t, err)

	grantScoped(t, ctx, fx, clientID, []string{"read"})
	markVerified(t, ctx, fx, clientID)
	expectIdentityHint(t, fx, false)
}

// A grant whose stored scope set is empty carries no identity either, so an
// issuer that now advertises openid earns the same reconnect offer.
func TestServeConsent_OffersIdentityReconnectForGrantWithNoScopes(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, "identity-no-scopes")
	fx = focusTypedConsentTunnel(t, ctx, fx, metaID, clientID, issuerID, "identity-no-scopes-member")

	advertise(t, ctx, fx, issuerID, []string{"read", "openid"})
	grantScoped(t, ctx, fx, clientID, []string{})
	markVerified(t, ctx, fx, clientID)
	expectIdentityHint(t, fx, true)
}
