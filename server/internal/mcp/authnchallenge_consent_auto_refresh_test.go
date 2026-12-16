package mcp_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	featurerepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
)

// An organization with no feature rows still sees auto refresh on for a grant
// that can refresh, even when its stored preference is off.
func TestServeConsent_AutoRefreshOnWithoutFeatureRows(t *testing.T) {
	t.Parallel()
	html := renderAutoRefreshConsent(t, "auto-refresh-on", true)
	require.Contains(t, html, "Auto refresh on.")
	require.NotContains(t, html, "data-auto-refresh-managed")
	require.NotContains(t, html, "data-auto-refresh-select")
	require.NotContains(t, html, `id="auto-refresh-form"`)
	require.NotContains(t, html, `name="auto_refresh"`)
}

// A grant with no refresh token cannot be refreshed, so the card does not say it is.
func TestServeConsent_NoAutoRefreshLineWithoutRefreshToken(t *testing.T) {
	t.Parallel()
	html := renderAutoRefreshConsent(t, "auto-refresh-none", false)
	require.NotContains(t, html, "data-auto-refresh-line")
	require.NotContains(t, html, "Auto refresh on.")
}

func renderAutoRefreshConsent(t *testing.T, tag string, withRefreshToken bool) string {
	t.Helper()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, tag)
	fx = focusTypedConsentTunnel(t, ctx, fx, metaID, clientID, issuerID, tag+"-member")

	for _, name := range []string{"remote_session_auto_refresh", "remote_session_auto_refresh_enforced"} {
		enabled, err := featurerepo.New(fx.ti.conn).IsFeatureEnabled(ctx, featurerepo.IsFeatureEnabledParams{OrganizationID: fx.orgID, FeatureName: name})
		require.NoError(t, err)
		require.False(t, enabled, name)
	}

	encrypted := sealSessionToken(t, ctx, fx.ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "token-"+clientID.String())
	refreshToken := pgtype.Text{String: "", Valid: false}
	if withRefreshToken {
		refreshToken = conv.ToPGText(sealSessionToken(t, ctx, fx.ti.conn, clientID, upstreamtokens.RemoteSessionRefreshToken, "refresh-"+clientID.String()))
	}
	_, err := remotesessions_repo.New(fx.ti.conn).UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               fx.subject,
		UserSessionIssuerID:      fx.shared,
		RemoteSessionClientID:    clientID,
		AccessTokenOrgEncrypted:  encrypted,
		AccessExpiresAt:          pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		RefreshTokenOrgEncrypted: refreshToken,
		AuthorizationExpiresAt:   pgtype.Timestamptz{Valid: false},
		RefreshExpiresAt:         pgtype.Timestamptz{Valid: false},
		Scopes:                   []string{"read"},
		Resource:                 conv.ToPGTextEmpty(""),
		AutoRefresh:              false,
	})
	require.NoError(t, err)
	markVerified(t, ctx, fx, clientID)

	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Contains(t, html, "1 of 1 connected")
	return html
}
