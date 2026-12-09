package usersessions_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	gen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// An issuer's inactivity timeout round-trips through create, get, list and
// update: omitted leaves it unchanged, 0 removes it, and each change lands in
// the update audit snapshots.
func TestUserSessionIssuerInactivityTimeout(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	created, err := ti.service.CreateUserSessionIssuer(ctx, &gen.CreateUserSessionIssuerPayload{
		Slug:                            "inactivity",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            24 * 30,
		SessionInactivityTimeoutSeconds: new(7200),
	})
	require.NoError(t, err)
	require.Equal(t, new(7200), created.SessionInactivityTimeoutSeconds)
	require.Equal(t, 24*30, created.SessionDurationHours, "the maximum stays independent of the timeout")

	got, err := ti.service.GetUserSessionIssuer(ctx, &gen.GetUserSessionIssuerPayload{ID: &created.ID})
	require.NoError(t, err)
	require.Equal(t, new(7200), got.SessionInactivityTimeoutSeconds)

	listed, err := ti.service.ListUserSessionIssuers(ctx, &gen.ListUserSessionIssuersPayload{})
	require.NoError(t, err)
	require.Len(t, listed.Items, 1)
	require.Equal(t, new(7200), listed.Items[0].SessionInactivityTimeoutSeconds)

	slug := "inactivity-renamed"
	renamed, err := ti.service.UpdateUserSessionIssuer(ctx, &gen.UpdateUserSessionIssuerPayload{ID: created.ID, Slug: &slug})
	require.NoError(t, err)
	require.Equal(t, new(7200), renamed.SessionInactivityTimeoutSeconds, "omitting the timeout keeps it")

	updated, err := ti.service.UpdateUserSessionIssuer(ctx, &gen.UpdateUserSessionIssuerPayload{ID: created.ID, SessionInactivityTimeoutSeconds: new(3600)})
	require.NoError(t, err)
	require.Equal(t, new(3600), updated.SessionInactivityTimeoutSeconds)
	requireIssuerUpdateAudit(t, ti, float64(7200), float64(3600))

	cleared, err := ti.service.UpdateUserSessionIssuer(ctx, &gen.UpdateUserSessionIssuerPayload{ID: created.ID, SessionInactivityTimeoutSeconds: new(0)})
	require.NoError(t, err)
	require.Nil(t, cleared.SessionInactivityTimeoutSeconds, "0 removes the timeout")
	require.Equal(t, 24*30, cleared.SessionDurationHours)
	requireIssuerUpdateAudit(t, ti, float64(3600), nil)
}

func requireIssuerUpdateAudit(t *testing.T, ti *testInstance, before, after any) {
	t.Helper()

	record, err := audittest.LatestAuditLogByAction(t.Context(), ti.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	beforeSnapshot, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	afterSnapshot, err := audittest.DecodeAuditData(record.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, before, beforeSnapshot["SessionInactivityTimeoutSeconds"])
	require.Equal(t, after, afterSnapshot["SessionInactivityTimeoutSeconds"])
}

func TestUserSessionIssuerInactivityTimeoutValidation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	for name, seconds := range map[string]int{"below the floor": 3599, "negative": -1} {
		_, err := ti.service.CreateUserSessionIssuer(ctx, &gen.CreateUserSessionIssuerPayload{
			Slug:                            "invalid-inactivity",
			AuthnChallengeMode:              "interactive",
			SessionDurationHours:            24,
			SessionInactivityTimeoutSeconds: new(seconds),
		})
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.ErrorContains(t, err, "session_inactivity_timeout_seconds", name)
	}

	created, err := ti.service.CreateUserSessionIssuer(ctx, &gen.CreateUserSessionIssuerPayload{
		Slug:                 "valid-inactivity",
		AuthnChallengeMode:   "interactive",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)
	require.Nil(t, created.SessionInactivityTimeoutSeconds, "omitted means no inactivity timeout")

	for _, seconds := range []int{1, 3599, -3600} {
		_, err := ti.service.UpdateUserSessionIssuer(ctx, &gen.UpdateUserSessionIssuerPayload{ID: created.ID, SessionInactivityTimeoutSeconds: new(seconds)})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}

	_, err = ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
		Slug:                            "org-invalid-inactivity",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            24,
		SessionInactivityTimeoutSeconds: new(60),
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

// A project member keeps project:write for an issuer's other fields, but
// changing how long its sessions last needs org:admin.
func TestUserSessionIssuerSessionLimitsRequireOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	member := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()))
	admin := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
	)

	// Guided setup creates a 24-hour issuer with no inactivity timeout.
	guided, err := ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                 "guided-setup",
		AuthnChallengeMode:   "interactive",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)
	require.Equal(t, 24, guided.SessionDurationHours)
	require.Nil(t, guided.SessionInactivityTimeoutSeconds)

	_, err = ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                 "default-length",
		AuthnChallengeMode:   "interactive",
		SessionDurationHours: 14 * 24,
	})
	require.NoError(t, err, "the 14-day default is open to project members")

	_, err = ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                 "long-length",
		AuthnChallengeMode:   "interactive",
		SessionDurationHours: 14*24 + 1,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	defaults, err := ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                            "member-defaults",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            45 * 24,
		SessionInactivityTimeoutSeconds: new(7 * 24 * 3600),
	})
	require.NoError(t, err, "the 1-week / 45-day default is open to project members")
	require.Equal(t, 45*24, defaults.SessionDurationHours)
	require.Equal(t, new(7*24*3600), defaults.SessionInactivityTimeoutSeconds)

	_, err = ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                            "member-tighter",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            24,
		SessionInactivityTimeoutSeconds: new(3600),
	})
	require.NoError(t, err, "limits tighter than the default are open to project members")

	_, err = ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                            "member-long-inactivity",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            24,
		SessionInactivityTimeoutSeconds: new(7*24*3600 + 1),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                            "member-long-maximum",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            45*24 + 1,
		SessionInactivityTimeoutSeconds: new(3600),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                 "member-fixed-45-days",
		AuthnChallengeMode:   "interactive",
		SessionDurationHours: 45 * 24,
	})
	requireOopsCode(t, err, oops.CodeForbidden) // a fixed length beyond 14 days with no inactivity timeout stays admin-only

	_, err = ti.service.CreateUserSessionIssuer(member, &gen.CreateUserSessionIssuerPayload{
		Slug:                            "member-no-inactivity",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            24,
		SessionInactivityTimeoutSeconds: new(0),
	})
	require.NoError(t, err, "0 is the default, not a setting")

	slug := "guided-setup-renamed"
	_, err = ti.service.UpdateUserSessionIssuer(member, &gen.UpdateUserSessionIssuerPayload{ID: guided.ID, Slug: &slug})
	require.NoError(t, err, "other fields keep project:write")

	_, err = ti.service.UpdateUserSessionIssuer(member, &gen.UpdateUserSessionIssuerPayload{ID: guided.ID, SessionDurationHours: new(24)})
	require.NoError(t, err, "resending the stored length is not a change")

	_, err = ti.service.UpdateUserSessionIssuer(member, &gen.UpdateUserSessionIssuerPayload{ID: guided.ID, SessionInactivityTimeoutSeconds: new(0)})
	require.NoError(t, err, "clearing an unset timeout is not a change")

	_, err = ti.service.UpdateUserSessionIssuer(member, &gen.UpdateUserSessionIssuerPayload{ID: guided.ID, SessionDurationHours: new(12)})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.UpdateUserSessionIssuer(member, &gen.UpdateUserSessionIssuerPayload{ID: guided.ID, SessionInactivityTimeoutSeconds: new(3600)})
	requireOopsCode(t, err, oops.CodeForbidden)

	updated, err := ti.service.UpdateUserSessionIssuer(admin, &gen.UpdateUserSessionIssuerPayload{
		ID:                              guided.ID,
		SessionDurationHours:            new(24 * 30),
		SessionInactivityTimeoutSeconds: new(3600),
	})
	require.NoError(t, err)
	require.Equal(t, 24*30, updated.SessionDurationHours)
	require.Equal(t, new(3600), updated.SessionInactivityTimeoutSeconds)

	_, err = ti.service.UpdateUserSessionIssuer(member, &gen.UpdateUserSessionIssuerPayload{ID: guided.ID, SessionInactivityTimeoutSeconds: new(0)})
	requireOopsCode(t, err, oops.CodeForbidden)

	got, err := ti.service.GetUserSessionIssuer(member, &gen.GetUserSessionIssuerPayload{ID: &guided.ID})
	require.NoError(t, err)
	require.Equal(t, 24*30, got.SessionDurationHours, "a refused change leaves the issuer untouched")
	require.Equal(t, new(3600), got.SessionInactivityTimeoutSeconds)

	long, err := ti.service.CreateUserSessionIssuer(admin, &gen.CreateUserSessionIssuerPayload{
		Slug:                            "admin-long",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            24 * 90,
		SessionInactivityTimeoutSeconds: new(86400),
	})
	require.NoError(t, err)
	require.Equal(t, new(86400), long.SessionInactivityTimeoutSeconds)
}

func TestOrganizationUserSessionIssuerInactivityTimeout(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	created, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
		Slug:                            "org-inactivity",
		AuthnChallengeMode:              "interactive",
		SessionDurationHours:            24,
		SessionInactivityTimeoutSeconds: new(3600),
	})
	require.NoError(t, err)
	require.Equal(t, new(3600), created.SessionInactivityTimeoutSeconds)

	got, err := ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: created.ID})
	require.NoError(t, err)
	require.Equal(t, new(3600), got.SessionInactivityTimeoutSeconds)

	mode := "chain"
	unchanged, err := ti.service.UpdateIssuer(ctx, &orggen.UpdateIssuerPayload{ID: created.ID, AuthnChallengeMode: &mode})
	require.NoError(t, err)
	require.Equal(t, new(3600), unchanged.SessionInactivityTimeoutSeconds)

	updated, err := ti.service.UpdateIssuer(ctx, &orggen.UpdateIssuerPayload{ID: created.ID, SessionInactivityTimeoutSeconds: new(28800)})
	require.NoError(t, err)
	require.Equal(t, new(28800), updated.SessionInactivityTimeoutSeconds)
	requireIssuerUpdateAudit(t, ti, float64(3600), float64(28800))

	cleared, err := ti.service.UpdateIssuer(ctx, &orggen.UpdateIssuerPayload{ID: created.ID, SessionInactivityTimeoutSeconds: new(0)})
	require.NoError(t, err)
	require.Nil(t, cleared.SessionInactivityTimeoutSeconds)

	_, err = ti.service.UpdateIssuer(ctx, &orggen.UpdateIssuerPayload{ID: created.ID, SessionInactivityTimeoutSeconds: new(10)})
	requireOopsCode(t, err, oops.CodeBadRequest)
}
