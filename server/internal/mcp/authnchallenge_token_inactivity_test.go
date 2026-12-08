package mcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// inactivityClockTolerance absorbs the time between a test reading the clock
// and the server minting the session.
const inactivityClockTolerance = time.Minute

func inactivitySeconds(d time.Duration) pgtype.Int4 {
	return pgtype.Int4{Int32: int32(d / time.Second), Valid: true}
}

func noInactivityTimeout() pgtype.Int4 {
	return pgtype.Int4{Int32: 0, Valid: false}
}

func sessionDurationInterval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Days: 0, Months: 0, Valid: true}
}

// inactivityFixture is a refreshable user session on a private MCP server.
type inactivityFixture struct {
	toolset      hostedToolset
	issuer       usersessions_repo.UserSessionIssuer
	client       usersessions_repo.UserSessionClient
	refreshToken string
}

// seedInactivitySession seeds a refreshable session that records the given
// inactivity timeout and absolute deadline (both NULL for a session signed in
// before they were recorded) and accepts its refresh token until
// refreshExpiresAt.
func seedInactivitySession(t *testing.T, ctx context.Context, ti *testInstance, timeout pgtype.Int4, absoluteExpiresAt pgtype.Timestamptz, refreshExpiresAt time.Time) inactivityFixture {
	t.Helper()

	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	refreshToken := "refresh-" + uuid.NewString()
	refreshHash := sha256.Sum256([]byte(refreshToken))
	_, err := usersessions_repo.New(ti.conn).CreateUserSession(ctx, usersessions_repo.CreateUserSessionParams{
		UserSessionIssuerID:             issuer.ID,
		UserSessionClientID:             uuid.NullUUID{UUID: client.ID, Valid: true},
		SubjectUrn:                      urn.NewUserSubject("inactivity-user-" + uuid.NewString()),
		Jti:                             uuid.NewString(),
		RefreshTokenHash:                conv.ToPGText(base64.RawURLEncoding.EncodeToString(refreshHash[:])),
		RefreshExpiresAt:                pgtype.Timestamptz{Time: refreshExpiresAt, InfinityModifier: pgtype.Finite, Valid: true},
		ExpiresAt:                       pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), InfinityModifier: pgtype.Finite, Valid: true},
		SessionInactivityTimeoutSeconds: timeout,
		SessionAbsoluteExpiresAt:        absoluteExpiresAt,
	})
	require.NoError(t, err)
	return inactivityFixture{toolset: toolset, issuer: issuer, client: client, refreshToken: refreshToken}
}

func (f inactivityFixture) setIssuerLifetime(t *testing.T, ctx context.Context, ti *testInstance, sessionDuration time.Duration, timeout pgtype.Int4) {
	t.Helper()
	require.NoError(t, usersessions_repo.New(ti.conn).SetUserSessionIssuerLifetimeFixture(ctx, usersessions_repo.SetUserSessionIssuerLifetimeFixtureParams{
		SessionDuration:                 sessionDurationInterval(sessionDuration),
		SessionInactivityTimeoutSeconds: timeout,
		ID:                              f.issuer.ID,
		ProjectID:                       f.issuer.ProjectID,
	}))
}

// sessionFromResponse returns the session row a successful token response
// minted, with the response's refresh token.
func (f inactivityFixture) sessionFromResponse(t *testing.T, ctx context.Context, ti *testInstance, body string) (usersessions_repo.UserSession, string) {
	t.Helper()
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &response))
	claims, err := sessiontokens.NewSigner("test-jwt-secret").Validate(response.AccessToken, urn.NewUserSessionIssuer(f.issuer.ID).String())
	require.NoError(t, err)
	session, err := usersessions_repo.New(ti.conn).GetUserSessionByJTI(ctx, usersessions_repo.GetUserSessionByJTIParams{
		UserSessionIssuerID: f.issuer.ID,
		Jti:                 claims.ID,
	})
	require.NoError(t, err)
	return session, response.RefreshToken
}

// refresh rotates refreshToken and returns the successor row and its refresh
// token.
func (f inactivityFixture) refresh(t *testing.T, ctx context.Context, ti *testInstance, refreshToken string) (usersessions_repo.UserSession, string) {
	t.Helper()
	result := performRefreshRequest(ctx, ti, f.toolset.McpSlug.String, f.client.ClientID, refreshToken)
	require.NoError(t, result.err)
	require.Equal(t, http.StatusOK, result.code, result.body)
	return f.sessionFromResponse(t, ctx, ti, result.body)
}

// Signing in records the issuer's inactivity timeout and absolute deadline,
// and the refresh token is accepted for the inactivity timeout only.
func TestHandleTokenCode_RecordsInactivityTimeout(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	f := inactivityFixture{toolset: toolset, issuer: issuer, client: client, refreshToken: ""}
	f.setIssuerLifetime(t, ctx, ti, 30*24*time.Hour, inactivitySeconds(2*time.Hour))

	now := time.Now()
	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	w := postForm(t, ti, toolset.McpSlug.String, "token", codeGrantForm(client, code, verifier))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	session, _ := f.sessionFromResponse(t, ctx, ti, w.Body.String())

	require.Equal(t, inactivitySeconds(2*time.Hour), session.SessionInactivityTimeoutSeconds)
	require.WithinDuration(t, now.Add(30*24*time.Hour), session.SessionAbsoluteExpiresAt.Time, inactivityClockTolerance)
	require.WithinDuration(t, now.Add(2*time.Hour), session.RefreshExpiresAt.Time, inactivityClockTolerance)
	require.WithinDuration(t, now.Add(time.Hour), session.ExpiresAt.Time, inactivityClockTolerance)
}

// An inactivity timeout shorter than an access token's lifetime is raised to
// it, so a session in active use is never cut off between refreshes.
func TestHandleTokenCode_RaisesInactivityTimeoutToTheMinimum(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	f := inactivityFixture{toolset: toolset, issuer: issuer, client: client, refreshToken: ""}
	f.setIssuerLifetime(t, ctx, ti, 30*24*time.Hour, inactivitySeconds(10*time.Minute))

	now := time.Now()
	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	w := postForm(t, ti, toolset.McpSlug.String, "token", codeGrantForm(client, code, verifier))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	session, _ := f.sessionFromResponse(t, ctx, ti, w.Body.String())

	require.Equal(t, inactivitySeconds(mcp.MinimumInactivityTimeout), session.SessionInactivityTimeoutSeconds)
	require.WithinDuration(t, now.Add(mcp.MinimumInactivityTimeout), session.RefreshExpiresAt.Time, inactivityClockTolerance)
	// The access token lasts half the timeout, so a client that refreshes when
	// it expires still has half the timeout left to do so.
	require.WithinDuration(t, now.Add(mcp.MinimumInactivityTimeout/2), session.ExpiresAt.Time, inactivityClockTolerance)
	require.GreaterOrEqual(t, session.RefreshExpiresAt.Time.Sub(session.ExpiresAt.Time), mcp.MinimumInactivityTimeout/2-inactivityClockTolerance)
}

// Without an inactivity timeout the refresh token lasts the whole session.
func TestHandleTokenCode_WithoutInactivityTimeoutRefreshLastsTheSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	f := inactivityFixture{toolset: toolset, issuer: issuer, client: client, refreshToken: ""}
	f.setIssuerLifetime(t, ctx, ti, 30*24*time.Hour, noInactivityTimeout())

	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	w := postForm(t, ti, toolset.McpSlug.String, "token", codeGrantForm(client, code, verifier))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	session, _ := f.sessionFromResponse(t, ctx, ti, w.Body.String())

	require.False(t, session.SessionInactivityTimeoutSeconds.Valid)
	require.True(t, session.RefreshExpiresAt.Time.Equal(session.SessionAbsoluteExpiresAt.Time))
}

// A refresh inside the inactivity window succeeds and slides the refresh
// deadline; the absolute deadline is never extended across rotations.
func TestHandleTokenRefresh_SlidesRefreshDeadlineWithinAbsoluteDeadline(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	absoluteExpiresAt := time.Now().Add(10 * 24 * time.Hour).Truncate(time.Microsecond)
	f := seedInactivitySession(t, ctx, ti, inactivitySeconds(2*time.Hour), conv.ToPGTimestamptz(absoluteExpiresAt), time.Now().Add(30*time.Minute))
	f.setIssuerLifetime(t, ctx, ti, 30*24*time.Hour, inactivitySeconds(2*time.Hour))

	refreshToken := f.refreshToken
	for range 2 {
		now := time.Now()
		var successor usersessions_repo.UserSession
		successor, refreshToken = f.refresh(t, ctx, ti, refreshToken)
		require.Equal(t, inactivitySeconds(2*time.Hour), successor.SessionInactivityTimeoutSeconds)
		require.True(t, successor.SessionAbsoluteExpiresAt.Time.Equal(absoluteExpiresAt), "want %s, got %s", absoluteExpiresAt, successor.SessionAbsoluteExpiresAt.Time)
		require.WithinDuration(t, now.Add(2*time.Hour), successor.RefreshExpiresAt.Time, inactivityClockTolerance)
		require.WithinDuration(t, now.Add(time.Hour), successor.ExpiresAt.Time, inactivityClockTolerance)
	}
}

// Near the end of the session the absolute deadline caps both the refresh
// deadline and the access token.
func TestHandleTokenRefresh_AbsoluteDeadlineCapsRefreshAndAccess(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	absoluteExpiresAt := time.Now().Add(30 * time.Minute).Truncate(time.Microsecond)
	f := seedInactivitySession(t, ctx, ti, inactivitySeconds(2*time.Hour), conv.ToPGTimestamptz(absoluteExpiresAt), time.Now().Add(20*time.Minute))

	successor, _ := f.refresh(t, ctx, ti, f.refreshToken)
	require.True(t, successor.SessionAbsoluteExpiresAt.Time.Equal(absoluteExpiresAt))
	require.True(t, successor.RefreshExpiresAt.Time.Equal(absoluteExpiresAt), "want %s, got %s", absoluteExpiresAt, successor.RefreshExpiresAt.Time)
	require.True(t, successor.ExpiresAt.Time.Equal(absoluteExpiresAt), "want %s, got %s", absoluteExpiresAt, successor.ExpiresAt.Time)
}

// A refresh after the inactivity deadline is refused as an expired sign-in,
// though the session's absolute deadline is still ahead.
func TestHandleTokenRefresh_RefusesAfterInactivityDeadline(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	rec := mcpconnectionattemptstest.New(t)
	ti.service.SetConnectionRecorder(rec.Recorder)
	f := seedInactivitySession(t, ctx, ti, inactivitySeconds(2*time.Hour), conv.ToPGTimestamptz(time.Now().Add(10*24*time.Hour)), time.Now().Add(-time.Minute))

	result := performRefreshRequest(ctx, ti, f.toolset.McpSlug.String, f.client.ClientID, f.refreshToken)
	require.NoError(t, result.err)
	require.Equal(t, http.StatusBadRequest, result.code, result.body)
	require.Contains(t, result.body, "invalid_grant")
	require.Contains(t, result.body, "session has expired due to inactivity")

	row := rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeRefreshTokenExpired)
	require.Equal(t, "session_inactivity_expired", row.SubReason)
}

// A tighter issuer timeout applies from the session's next refresh.
func TestHandleTokenRefresh_AppliesTightenedIssuerTimeout(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := seedInactivitySession(t, ctx, ti, inactivitySeconds(4*time.Hour), conv.ToPGTimestamptz(time.Now().Add(10*24*time.Hour)), time.Now().Add(3*time.Hour))
	f.setIssuerLifetime(t, ctx, ti, 30*24*time.Hour, inactivitySeconds(2*time.Hour))

	now := time.Now()
	successor, _ := f.refresh(t, ctx, ti, f.refreshToken)
	require.Equal(t, inactivitySeconds(2*time.Hour), successor.SessionInactivityTimeoutSeconds)
	require.WithinDuration(t, now.Add(2*time.Hour), successor.RefreshExpiresAt.Time, inactivityClockTolerance)
}

// A looser issuer timeout applies only to new sign-ins.
func TestHandleTokenRefresh_KeepsRecordedTimeoutWhenIssuerLoosens(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := seedInactivitySession(t, ctx, ti, inactivitySeconds(2*time.Hour), conv.ToPGTimestamptz(time.Now().Add(10*24*time.Hour)), time.Now().Add(time.Hour))
	f.setIssuerLifetime(t, ctx, ti, 30*24*time.Hour, inactivitySeconds(8*time.Hour))

	now := time.Now()
	successor, _ := f.refresh(t, ctx, ti, f.refreshToken)
	require.Equal(t, inactivitySeconds(2*time.Hour), successor.SessionInactivityTimeoutSeconds)
	require.WithinDuration(t, now.Add(2*time.Hour), successor.RefreshExpiresAt.Time, inactivityClockTolerance)
}

// A session signed in before inactivity timeouts were recorded keeps its
// fixed refresh deadline and never adopts the issuer's timeout.
func TestHandleTokenRefresh_SessionWithoutRecordedTimeoutKeepsFixedDeadline(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	refreshExpiresAt := time.Now().Add(5 * 24 * time.Hour).Truncate(time.Microsecond)
	f := seedInactivitySession(t, ctx, ti, noInactivityTimeout(), pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, refreshExpiresAt)
	f.setIssuerLifetime(t, ctx, ti, 30*24*time.Hour, inactivitySeconds(2*time.Hour))

	successor, _ := f.refresh(t, ctx, ti, f.refreshToken)
	require.False(t, successor.SessionInactivityTimeoutSeconds.Valid, "the session does not adopt the issuer's timeout")
	require.True(t, successor.RefreshExpiresAt.Time.Equal(refreshExpiresAt), "want %s, got %s", refreshExpiresAt, successor.RefreshExpiresAt.Time)
	require.True(t, successor.SessionAbsoluteExpiresAt.Time.Equal(refreshExpiresAt), "the fixed deadline becomes the recorded absolute one")
}
