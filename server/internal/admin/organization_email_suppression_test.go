package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	audittestrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

const emailSuppressionAction = audit.ActionOrganizationEmailSuppressionUpdated

func TestOrganizationEmailSuppressionIndependentAndAudited(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	svc.SetEmailSuppressionWritesEnabled(true)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{SessionID: "session", OIDCSubject: "staff-placeholder", Name: "Operator", Email: "operator@example.test"})
	const id = "org_email_suppression_placeholder"
	seedOrg(t, ctx, db, orgFixture{id: id, name: "Example", slug: "email-suppression-example"})
	demotedAt := time.Now().UTC().Add(-time.Hour)
	seedTrial(t, ctx, db, trialFixture{orgID: id, tier: "enterprise", endsAt: demotedAt, demotedAt: &demotedAt})
	for _, suppressed := range []bool{true, true, false} {
		result, err := svc.SetOrganizationEmailSuppression(ctx, &gen.SetOrganizationEmailSuppressionPayload{ID: id, Suppressed: suppressed})
		require.NoError(t, err)
		require.Equal(t, suppressed, result.NonMarketingEmailSuppressedAt != nil)
		require.NotNil(t, result.NonMarketingEmailAutomaticallySuppressed)
		require.True(t, *result.NonMarketingEmailAutomaticallySuppressed)
		require.NotNil(t, result.TrialDemotedAt)
	}
	count, err := audittest.AuditLogCountByAction(ctx, db, emailSuppressionAction)
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
	event, err := audittest.LatestAuditLogByAction(ctx, db, emailSuppressionAction)
	require.NoError(t, err)
	require.Equal(t, "staff-placeholder", event.ActorID)
	require.Equal(t, id, event.SubjectID)
	require.Equal(t, "organization", event.SubjectType)
	require.NotNil(t, event.ActingSurface)
	require.Equal(t, string(audit.SurfaceAdmin), *event.ActingSurface)
	var before, after audit.OrganizationEmailSuppressionSnapshot
	require.NoError(t, json.Unmarshal(event.BeforeSnapshot, &before))
	require.NoError(t, json.Unmarshal(event.AfterSnapshot, &after))
	require.NotNil(t, before.ManualAt)
	require.Nil(t, after.ManualAt)
	require.True(t, before.Automatic)
	require.True(t, after.Automatic)
	internal, err := audittestrepo.New(db).GetAuditLogInternalBySubject(ctx, id)
	require.NoError(t, err)
	require.True(t, internal)
	// Conversion clears only the automatic cause.
	_, err = trialsrepo.New(db).MarkTrialConverted(ctx, id)
	require.NoError(t, err)
	result, err := svc.GetOrganization(ctx, &gen.GetOrganizationPayload{IDOrSlug: id})
	require.NoError(t, err)
	require.False(t, *result.NonMarketingEmailAutomaticallySuppressed)
}

func TestOrganizationEmailSuppressionAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	svc.SetEmailSuppressionWritesEnabled(true)
	const id = "org_email_suppression_rollback"
	seedOrg(t, ctx, db, orgFixture{id: id, name: "Example", slug: "suppression-rollback"})
	require.NoError(t, audittest.RejectAction(ctx, db, emailSuppressionAction))
	_, err := svc.SetOrganizationEmailSuppression(ctx, &gen.SetOrganizationEmailSuppressionPayload{ID: id, Suppressed: true})
	require.Error(t, err)
	state, err := ReadOrganizationEmailSuppression(ctx, db, id, false)
	require.NoError(t, err)
	require.Nil(t, state.ManualAt)
}

func TestOrganizationEmailSuppressionRequiresStaffSession(t *testing.T) {
	t.Parallel()
	svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("staff-placeholder", "operator@example.com")))
	svc.tracer = testenv.NewTracerProvider(t).Tracer("admin_test")
	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	for _, cookie := range []string{"", constants.SessionCookie} {
		req := httptest.NewRequest(http.MethodPost, "/admin/organization.emailSuppression.set", bytes.NewBufferString(`{"id":"org_placeholder","suppressed":true}`))
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: cookie, Value: "customer-session"})
			req.Header.Set("Authorization", "Bearer customer-key")
		}
		rec := httptest.NewRecorder()
		SessionMiddleware(mux).ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	}
}

func TestOrganizationEmailSuppressionWritesDefaultOff(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	for _, suppressed := range []bool{true, false} {
		// No database is configured: refusal must precede opening a transaction.
		_, err := svc.SetOrganizationEmailSuppression(t.Context(), &gen.SetOrganizationEmailSuppressionPayload{ID: "org_placeholder", Suppressed: suppressed})
		require.ErrorContains(t, err, "manual email suppression writes are disabled")
	}
	svc.SetEmailSuppressionWritesEnabled(true)
	require.NoError(t, svc.RequireEmailSuppressionWrites())
	svc.SetEmailSuppressionWritesEnabled(false)
	require.Error(t, svc.RequireEmailSuppressionWrites())
}

func TestOrganizationEmailSuppressionDetailUsesProjection(t *testing.T) {
	t.Parallel()
	svc := &Service{} // A detail without a card must not check out a second connection.
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	row := repo.AdminGetOrganizationRow{
		ID:                            "org_placeholder",
		NonMarketingEmailSuppressedAt: pgtype.Timestamptz{Time: at, Valid: true},
		TrialDemotedAt:                pgtype.Timestamptz{Time: at, Valid: true},
	}
	result, err := svc.adminOrganizationDetail(t.Context(), row)
	require.NoError(t, err)
	require.Equal(t, at.Format(time.RFC3339), *result.NonMarketingEmailSuppressedAt)
	require.True(t, *result.NonMarketingEmailAutomaticallySuppressed)
	row.TrialConvertedAt = pgtype.Timestamptz{Time: at, Valid: true}
	result, err = svc.adminOrganizationDetail(t.Context(), row)
	require.NoError(t, err)
	require.False(t, *result.NonMarketingEmailAutomaticallySuppressed)
}

func TestOrganizationEmailSuppressionTimestampAfterLock(t *testing.T) {
	t.Parallel()
	ctx, _, db := newTestAdminService(t)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	const id = "org_suppression_clock"
	seedOrg(t, ctx, db, orgFixture{id: id, name: "Example", slug: "suppression-clock"})
	blocker, err := db.Begin(ctx) //nolint:glint // notestingrawsql: hold the organization row lock while the staff writer waits.
	require.NoError(t, err)
	defer o11y.NoLogDefer(func() error { return blocker.Rollback(context.WithoutCancel(ctx)) })
	_, err = ReadOrganizationEmailSuppression(ctx, blocker, id, true)
	require.NoError(t, err)

	type mutationResult struct {
		state     OrganizationEmailSuppressionState
		updatedAt time.Time
		err       error
	}
	done := make(chan mutationResult, 1)
	go func() {
		tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: exercise the transaction mutator while another transaction holds its row lock.
		if err != nil {
			done <- mutationResult{err: err}
			return
		}
		defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })
		state, err := SetOrganizationEmailSuppressionTx(ctx, tx, id, true, urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder"), nil)
		if err != nil {
			done <- mutationResult{err: err}
			return
		}
		row, err := repo.New(tx).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{ID: id, AllowSlug: false})
		done <- mutationResult{state: state, updatedAt: row.UpdatedAt.Time, err: err}
	}()

	// Observe actual contention before recording the clock boundary and releasing
	// the holder. A transaction-start timestamp is necessarily before this boundary.
	testenv.WaitForBackendsBlockedBy(t, ctx, db, testenv.BackendPID(blocker), 1)
	released, err := testrepo.New(blocker).CurrentDatabaseTime(ctx)
	require.NoError(t, err)
	require.NoError(t, blocker.Commit(ctx))
	select {
	case result := <-done:
		require.NoError(t, result.err)
		require.NotNil(t, result.state.ManualAt)
		require.False(t, result.state.ManualAt.Before(released.Time))
		require.True(t, result.updatedAt.Equal(*result.state.ManualAt))
	case <-ctx.Done():
		t.Fatal("suppression writer did not finish after the lock was released:", ctx.Err())
	}
}

func TestOrganizationEmailSuppressionStrictJSON(t *testing.T) {
	t.Parallel()
	svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("strict-subject", "operator@example.com")))
	svc.tracer = testenv.NewTracerProvider(t).Tracer("admin_test")
	sessionID, err := svc.sessions.Store(t.Context(), StoreParams{Email: "operator@example.com", Name: "Test Operator", OIDCSubject: "strict-subject", HD: testAdminHD, AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresAt: time.Now().Add(time.Hour)})
	require.NoError(t, err)
	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	const valid = `{"id":"org_placeholder","suppressed":false}`
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"id":"org_placeholder","suppressed":true,"unknown":true}`, http.StatusBadRequest},
		{valid + ` {}`, http.StatusBadRequest},
		{valid + strings.Repeat(" ", maxAdminJSONBodyBytes), http.StatusRequestEntityTooLarge},
		{valid, http.StatusServiceUnavailable}, // Valid request reaches the disabled write gate.
	} {
		req := httptest.NewRequest(http.MethodPost, "/admin/organization.emailSuppression.set", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: sessionID})
		rec := httptest.NewRecorder()
		SessionMiddleware(mux).ServeHTTP(rec, req)
		require.Equal(t, tc.status, rec.Code, rec.Body.String())
	}
}
