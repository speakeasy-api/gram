package admin

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

type revocationFixtureKey struct {
	id        uuid.UUID
	plaintext string
	hash      string
}

// revocationFixture seeds org_rev_a (projects alpha and beta, plus one key bound
// to no project) and org_rev_b (project gamma). Every key starts live.
type revocationFixture struct {
	alphaProject uuid.UUID
	betaProject  uuid.UUID
	gammaProject uuid.UUID
	keys         map[string]revocationFixtureKey
}

func seedRevocationFixture(t *testing.T, ctx context.Context, conn *pgxpool.Pool) revocationFixture {
	t.Helper()
	seedOrg(t, ctx, conn, orgFixture{id: "org_rev_a", name: "Rev A", slug: "rev-a"})
	seedOrg(t, ctx, conn, orgFixture{id: "org_rev_b", name: "Rev B", slug: "rev-b"})
	alpha := seedProject(t, ctx, conn, "org_rev_a", "alpha")
	beta := seedProject(t, ctx, conn, "org_rev_a", "beta")
	gamma := seedProject(t, ctx, conn, "org_rev_b", "gamma")

	_, err := usersrepo.New(conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID:          "user_rev_seed",
		Email:       "rev-seed@example.com",
		DisplayName: "Rev Seed",
		PhotoUrl:    pgtype.Text{},
		Admin:       false,
	})
	require.NoError(t, err)

	f := revocationFixture{alphaProject: alpha, betaProject: beta, gammaProject: gamma, keys: map[string]revocationFixtureKey{}}
	create := func(name, orgID string, project uuid.NullUUID) {
		plaintext, hash, prefix, err := auth.GenerateAPIKeyMaterial("gram_local_")
		require.NoError(t, err)
		row, err := keysrepo.New(conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
			OrganizationID:  orgID,
			ProjectID:       project,
			CreatedByUserID: "user_rev_seed",
			Name:            name,
			KeyPrefix:       prefix,
			KeyHash:         hash,
			Scopes:          []string{"consumer"},
		})
		require.NoError(t, err)
		f.keys[name] = revocationFixtureKey{id: row.ID, plaintext: plaintext, hash: hash}
	}
	create("alpha-1", "org_rev_a", uuid.NullUUID{UUID: alpha, Valid: true})
	create("alpha-2", "org_rev_a", uuid.NullUUID{UUID: alpha, Valid: true})
	create("beta-1", "org_rev_a", uuid.NullUUID{UUID: beta, Valid: true})
	create("org-wide", "org_rev_a", uuid.NullUUID{})
	create("gamma-1", "org_rev_b", uuid.NullUUID{UUID: gamma, Valid: true})
	return f
}

func liveKey(t *testing.T, ctx context.Context, conn *pgxpool.Pool, hash string) bool {
	t.Helper()
	_, err := keysrepo.New(conn).GetAPIKeyByKeyHash(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	require.NoError(t, err)
	return true
}

func revokedNames(f revocationFixture, keys []*gen.AdminRevocableAPIKey) []string {
	byID := map[string]string{}
	for name, k := range f.keys {
		byID[k.id.String()] = name
	}
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		names = append(names, byID[k.ID])
	}
	sort.Strings(names)
	return names
}

func TestRevokeAPIKeys_RevokesExactlyTheTargetedKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		scope  string
		values func(f revocationFixture) []string
		want   []string
	}{
		{name: "one key by ID", scope: "key", values: func(f revocationFixture) []string { return []string{f.keys["alpha-1"].id.String()} }, want: []string{"alpha-1"}},
		{name: "one key by its full value", scope: "key", values: func(f revocationFixture) []string { return []string{f.keys["gamma-1"].plaintext} }, want: []string{"gamma-1"}},
		{name: "one key by a pasted Authorization header in any case", scope: "key", values: func(f revocationFixture) []string { return []string{"BEARER " + f.keys["gamma-1"].plaintext} }, want: []string{"gamma-1"}},
		{name: "every key in a project", scope: "project", values: func(f revocationFixture) []string { return []string{f.betaProject.String()} }, want: []string{"beta-1"}},
		{name: "every key in several projects across organizations", scope: "project", values: func(f revocationFixture) []string {
			return []string{f.betaProject.String(), f.gammaProject.String(), f.betaProject.String()}
		}, want: []string{"beta-1", "gamma-1"}},
		{name: "every key in an organization by slug", scope: "organization", values: func(revocationFixture) []string { return []string{"rev-a"} }, want: []string{"alpha-1", "alpha-2", "beta-1", "org-wide"}},
		{name: "every key in an organization by ID", scope: "organization", values: func(revocationFixture) []string { return []string{"org_rev_b"} }, want: []string{"gamma-1"}},
		{name: "every key in several organizations by ID and slug", scope: "organization", values: func(revocationFixture) []string { return []string{"rev-a", "org_rev_b", "org_rev_a"} }, want: []string{"alpha-1", "alpha-2", "beta-1", "gamma-1", "org-wide"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, conn := newTestAdminService(t)
			ctx = withStaffOperator(ctx)
			f := seedRevocationFixture(t, ctx, conn)
			values := tt.values(f)

			preview, err := svc.PreviewAPIKeyRevocation(ctx, &gen.PreviewAPIKeyRevocationPayload{Scope: tt.scope, Values: values})
			require.NoError(t, err)
			require.Equal(t, tt.want, revokedNames(f, preview.Keys), "preview lists exactly the keys revoke will remove")
			for name, k := range f.keys {
				require.True(t, liveKey(t, ctx, conn, k.hash), "%s: preview must not revoke anything", name)
			}

			result, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: tt.scope, Values: values, KeyIds: previewIDs(preview.Keys)})
			require.NoError(t, err)
			require.Equal(t, len(tt.want), result.RevokedCount)
			require.Equal(t, tt.want, revokedNames(f, result.RevokedKeys))

			for name, k := range f.keys {
				revoked := false
				for _, w := range tt.want {
					revoked = revoked || w == name
				}
				require.Equal(t, !revoked, liveKey(t, ctx, conn, k.hash), "%s: authentication lookup after revocation", name)
			}

			audited, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionKeyRevoke)
			require.NoError(t, err)
			require.Equal(t, int64(len(tt.want)), audited, "one revoke audit entry per key")

			_, err = svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: tt.scope, Values: values, KeyIds: previewIDs(preview.Keys)})
			requireConflict(t, err, "selected keys that are already revoked")
		})
	}
}

// withStaffOperator signs ctx in as a staff operator, as the admin auth
// middleware does; a revocation names its operator in every audit entry.
func withStaffOperator(ctx context.Context) context.Context {
	return contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{OIDCSubject: "staff-revoker", Name: "Staff Revoker", Email: "staff-revoker@example.test"})
}

func TestRevokeAPIKeys_RefusesWithoutAStaffOperator(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	f := seedRevocationFixture(t, ctx, conn)

	_, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "key", Values: keyIDs(f, "alpha-1"), KeyIds: keyIDs(f, "alpha-1")})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
	_, err = keysrepo.New(conn).GetAPIKeyByKeyHash(ctx, f.keys["alpha-1"].hash)
	require.NoError(t, err, "nothing is revoked without an operator")
}

func TestRevokeAPIKeys_RejectsBadTargets(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	ctx = withStaffOperator(ctx)
	seeded := seedRevocationFixture(t, ctx, conn)

	for _, tc := range []struct {
		scope  string
		values []string
		code   oops.Code
	}{
		{scope: "project", values: []string{"not-a-uuid"}, code: oops.CodeBadRequest},
		{scope: "organization", values: []string{"no-such-org"}, code: oops.CodeNotFound},
		{scope: "organization", values: []string{"rev-a", "no-such-org"}, code: oops.CodeNotFound},
		{scope: "key", values: []string{"   "}, code: oops.CodeBadRequest},
		{scope: "key", values: []string{uuid.NewString(), uuid.NewString()}, code: oops.CodeBadRequest},
		{scope: "organization", values: []string{}, code: oops.CodeBadRequest},
		{scope: "everything", values: []string{"x"}, code: oops.CodeBadRequest},
	} {
		_, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: tc.scope, Values: tc.values, KeyIds: []string{seeded.keys["alpha-1"].id.String()}})
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable, "%s=%q", tc.scope, tc.values)
		require.Equal(t, tc.code, shareable.Code, "%s=%q", tc.scope, tc.values)
	}
	for _, keyIDs := range [][]string{{}, {"not-a-uuid"}} {
		_, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "organization", Values: []string{"rev-a"}, KeyIds: keyIDs})
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable, "key_ids=%q", keyIDs)
		require.Equal(t, oops.CodeBadRequest, shareable.Code, "key_ids=%q", keyIDs)
	}
	for name, k := range seeded.keys {
		require.True(t, liveKey(t, ctx, conn, k.hash), "%s: a rejected target revokes nothing", name)
	}
}

func requireConflict(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable, msgAndArgs...)
	require.Equal(t, oops.CodeConflict, shareable.Code, msgAndArgs...)
}

func keyIDs(f revocationFixture, names ...string) []string {
	ids := make([]string, 0, len(names))
	for _, name := range names {
		ids = append(ids, f.keys[name].id.String())
	}
	return ids
}

func TestRevokeAPIKeys_RevokesOnlyTheSelectedKeys(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	ctx = withStaffOperator(ctx)
	f := seedRevocationFixture(t, ctx, conn)

	result, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "organization", Values: []string{"rev-a"}, KeyIds: keyIDs(f, "alpha-1", "org-wide", "alpha-1")})
	require.NoError(t, err)
	require.Equal(t, 2, result.RevokedCount)
	require.Equal(t, []string{"alpha-1", "org-wide"}, revokedNames(f, result.RevokedKeys))

	for name, k := range f.keys {
		want := name != "alpha-1" && name != "org-wide"
		require.Equal(t, want, liveKey(t, ctx, conn, k.hash), "%s: only selected keys are revoked", name)
	}
	audited, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Equal(t, int64(2), audited, "one revoke audit entry per selected key")
}

func TestRevokeAPIKeys_RefusesASelectedKeyOutsideTheTarget(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	ctx = withStaffOperator(ctx)
	f := seedRevocationFixture(t, ctx, conn)

	_, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "project", Values: []string{f.alphaProject.String()}, KeyIds: keyIDs(f, "alpha-1", "gamma-1")})
	requireConflict(t, err, "gamma-1 belongs to another organization's project")
	_, err = svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "project", Values: []string{f.alphaProject.String()}, KeyIds: []string{uuid.NewString()}})
	requireConflict(t, err, "an ID that names no key")

	for name, k := range f.keys {
		require.True(t, liveKey(t, ctx, conn, k.hash), "%s: a refused revocation revokes nothing", name)
	}
}

func TestRevokeAPIKeys_RefusesASelectedKeyThatIsAlreadyRevoked(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	ctx = withStaffOperator(ctx)
	f := seedRevocationFixture(t, ctx, conn)

	_, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "key", Values: keyIDs(f, "alpha-1"), KeyIds: keyIDs(f, "alpha-1")})
	require.NoError(t, err)

	_, err = svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "organization", Values: []string{"rev-a"}, KeyIds: keyIDs(f, "alpha-1", "beta-1")})
	requireConflict(t, err, "alpha-1 was revoked after the preview")
	require.True(t, liveKey(t, ctx, conn, f.keys["beta-1"].hash), "the other selected key stays live when the request is refused")
}

func previewIDs(keys []*gen.AdminRevocableAPIKey) []string {
	ids := make([]string, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, k.ID)
	}
	return ids
}

func TestRevokeAPIKeys_LeavesAKeyIssuedAfterThePreviewAlone(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	ctx = withStaffOperator(ctx)
	f := seedRevocationFixture(t, ctx, conn)

	preview, err := svc.PreviewAPIKeyRevocation(ctx, &gen.PreviewAPIKeyRevocationPayload{Scope: "organization", Values: []string{"rev-a"}})
	require.NoError(t, err)
	require.Len(t, preview.Keys, 4)

	// A key issued after the preview is not revoked under an approval that never showed it.
	_, hash, prefix, err := auth.GenerateAPIKeyMaterial("gram_local_")
	require.NoError(t, err)
	_, err = keysrepo.New(conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID: "org_rev_a", ProjectID: uuid.NullUUID{}, CreatedByUserID: "user_rev_seed",
		Name: "issued-after-preview", KeyPrefix: prefix, KeyHash: hash, Scopes: []string{"consumer"},
	})
	require.NoError(t, err)

	result, err := svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "organization", Values: []string{"rev-a"}, KeyIds: previewIDs(preview.Keys)})
	require.NoError(t, err)
	require.Equal(t, 4, result.RevokedCount)
	for name, k := range f.keys {
		require.Equal(t, name == "gamma-1", liveKey(t, ctx, conn, k.hash), "%s", name)
	}
	require.True(t, liveKey(t, ctx, conn, hash), "the key issued after the preview stays live")
}

func seedAgentKey(t *testing.T, ctx context.Context, conn *pgxpool.Pool, name string, expiresAt time.Time) keysrepo.ApiKey {
	t.Helper()
	policy, err := runtimepolicy.NewDelegatedPolicy(runtimepolicy.CurrentDelegatedPolicyVersion, []authz.Grant{
		authz.NewGrant(authz.ScopeProjectRead, uuid.NewString()),
	})
	require.NoError(t, err)
	raw, err := runtimepolicy.EncodeDelegatedPolicy(runtimepolicy.CurrentDelegatedPolicyVersion, policy)
	require.NoError(t, err)
	_, hash, prefix, err := auth.GenerateAPIKeyMaterial("gram_local_")
	require.NoError(t, err)
	key, err := keysrepo.New(conn).CreateAgentAPIKey(ctx, keysrepo.CreateAgentAPIKeyParams{
		OrganizationID: "org_rev_a", CreatedByUserID: "user_rev_seed", Name: name, KeyPrefix: prefix, KeyHash: hash,
		SubjectUrn:             conv.ToPGText(urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()).String()),
		DelegatedGrants:        raw,
		DelegatedGrantsVersion: pgtype.Int4{Int32: int32(runtimepolicy.CurrentDelegatedPolicyVersion), Valid: true},
		ExpiresAt:              pgtype.Timestamptz{Time: expiresAt, InfinityModifier: 0, Valid: true},
	})
	require.NoError(t, err)
	return key
}

func TestRevokeAPIKeys_AgentKeysKeepTheirCredentialInTheAuditAndExpiredKeysAreSkipped(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	ctx = withStaffOperator(ctx)
	seedRevocationFixture(t, ctx, conn)
	agent := seedAgentKey(t, ctx, conn, "agent-live", time.Now().Add(24*time.Hour))
	expired := seedAgentKey(t, ctx, conn, "agent-expired", time.Now().Add(-time.Hour))

	preview, err := svc.PreviewAPIKeyRevocation(ctx, &gen.PreviewAPIKeyRevocationPayload{Scope: "organization", Values: []string{"org_rev_a"}})
	require.NoError(t, err)
	ids := previewIDs(preview.Keys)
	require.Len(t, ids, 5, "the four org keys plus the live agent key")
	require.Contains(t, ids, agent.ID.String())
	require.NotContains(t, ids, expired.ID.String(), "an expired key no longer authenticates, so it is not live")

	_, err = svc.RevokeAPIKeys(ctx, &gen.RevokeAPIKeysPayload{Scope: "organization", Values: []string{"org_rev_a"}, KeyIds: ids})
	require.NoError(t, err)

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionKeyRevoke, agent.ID.String())
	require.NoError(t, err)
	require.Equal(t, "org_rev_a", record.OrganizationID)
	require.Contains(t, string(record.Metadata), "agent_credential")
	require.Contains(t, string(record.Metadata), agent.SubjectUrn.String)
}

func TestPreviewAPIKeyRevocation_DoesNotBlockKeyUsageWrites(t *testing.T) {
	t.Parallel()
	ctx, _, conn := newTestAdminService(t)
	f := seedRevocationFixture(t, ctx, conn)

	// Hold a preview's transaction open, as PreviewAPIKeyRevocation does until it rolls back.
	tx, err := conn.Begin(ctx) //nolint:glint // notestingrawsql: the preview runs in the caller's transaction, as the admin handler does.
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	preview, err := keys.StaffListAPIKeysForRevocationTx(ctx, tx, keys.StaffOrganizationsTarget("org_rev_a"))
	require.NoError(t, err)
	require.Len(t, preview, 4)

	// Authentication records key usage on its own connection; a preview must not make it wait.
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	require.NoError(t, keysrepo.New(conn).UpdateAPIKeyLastAccessedAt(writeCtx, f.keys["alpha-1"].id))
}

func TestStaffListAPIKeysForRevocation_DescribesLockedKeysThatExpiredSinceLocking(t *testing.T) {
	t.Parallel()
	ctx, _, conn := newTestAdminService(t)
	seedRevocationFixture(t, ctx, conn)
	// Stands in for a key locked as live that expired before the revoke path described it.
	expired := seedAgentKey(t, ctx, conn, "expired-after-lock", time.Now().Add(-time.Minute))

	rows, err := keysrepo.New(conn).StaffListAPIKeysForRevocation(ctx, keysrepo.StaffListAPIKeysForRevocationParams{
		KeyID:           uuid.NullUUID{},
		KeyHash:         pgtype.Text{},
		ProjectIds:      nil,
		OrganizationIds: []string{"org_rev_a"},
		KeyIds:          []uuid.UUID{expired.ID},
		RowLimit:        keys.MaxStaffRevocationKeys + 1,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1, "a revoked key is reported even if it expired after it was locked")
	require.Equal(t, expired.ID, rows[0].ID)
}

// revocationLockExpiryMargin is how long the selected key stays live after it
// is seeded. It only needs to cover starting the revocation and seeing it wait
// on the row lock; the test then waits for the database clock to pass it.
const revocationLockExpiryMargin = 1500 * time.Millisecond

func TestStaffRevokeAPIKeysTx_RefusesAKeyThatExpiredWhileWaitingForItsLock(t *testing.T) {
	t.Parallel()
	ctx, _, conn := newTestAdminService(t)
	f := seedRevocationFixture(t, ctx, conn)
	dbNow, err := keysrepo.New(conn).CurrentDatabaseTime(ctx)
	require.NoError(t, err)
	expiresAt := dbNow.Time.Add(revocationLockExpiryMargin)
	expiring := seedAgentKey(t, ctx, conn, "expires-while-locked", expiresAt)
	other := f.keys["alpha-1"]

	// Another transaction holds the key's row lock and releases it without
	// writing, so PostgreSQL never rechecks the lock query's expiry predicate.
	blocker, err := conn.Begin(ctx) //nolint:glint // notestingrawsql: hold a row lock across the revocation, as a concurrent writer would.
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(context.WithoutCancel(ctx)) })
	_, err = keysrepo.New(blocker).GetAPIKeyByIDForUpdate(ctx, keysrepo.GetAPIKeyByIDForUpdateParams{ID: expiring.ID, OrganizationID: "org_rev_a"})
	require.NoError(t, err)

	revokeTx, err := conn.Begin(ctx) //nolint:glint // notestingrawsql: StaffRevokeAPIKeysTx runs in the caller's transaction, as the admin handler does.
	require.NoError(t, err)
	t.Cleanup(func() { _ = revokeTx.Rollback(context.WithoutCancel(ctx)) })
	done := make(chan error, 1)
	go func() {
		_, err := keys.StaffRevokeAPIKeysTx(ctx, revokeTx, audit.NewLogger(), keys.StaffOrganizationsTarget("org_rev_a"),
			[]uuid.UUID{expiring.ID, other.id}, urn.NewPrincipal(urn.PrincipalTypeUser, "staff"), nil)
		done <- err
	}()

	testenv.WaitForBackendsBlockedBy(t, ctx, conn, testenv.BackendPID(blocker), 1)
	require.Eventually(t, func() bool {
		now, err := keysrepo.New(conn).CurrentDatabaseTime(ctx)
		return err == nil && now.Time.After(expiresAt)
	}, 10*time.Second, 50*time.Millisecond, "the database clock passes the key's expiry while the revocation waits")
	require.NoError(t, blocker.Rollback(ctx))

	require.ErrorIs(t, <-done, keys.ErrStaffRevocationChanged)
	require.NoError(t, revokeTx.Rollback(ctx))
	for _, id := range []uuid.UUID{expiring.ID, other.id} {
		key, err := keysrepo.New(conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: id, OrganizationID: "org_rev_a"})
		require.NoError(t, err)
		require.False(t, key.Deleted, "a refused revocation revokes nothing")
	}
	audited, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Zero(t, audited)
}

func TestSearchAPIKeyRevocationTargets_FindsTargetsByNameWithLiveKeyCountsAndInternalFlag(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	f := seedRevocationFixture(t, ctx, conn)
	svc.staffOrg = staff.NewOrganization("org_rev_b")
	// An expired key is not live, so it does not count.
	seedAgentKey(t, ctx, conn, "agent-expired", time.Now().Add(-time.Hour))

	orgs, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "organization", Q: new("Rev"), Limit: 20})
	require.NoError(t, err)
	require.Len(t, orgs.Targets, 2)
	require.Equal(t, "org_rev_a", orgs.Targets[0].ID)
	require.Equal(t, int64(4), orgs.Targets[0].LiveKeyCount)
	require.False(t, orgs.Targets[0].Internal)
	require.Equal(t, "org_rev_b", orgs.Targets[1].ID)
	require.Equal(t, int64(1), orgs.Targets[1].LiveKeyCount)
	require.True(t, orgs.Targets[1].Internal, "the staff organization is internal")

	// A project matches by its organization's name too, and an exact ID ranks first.
	projects, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "project", Q: new("rev b"), Limit: 20})
	require.NoError(t, err)
	require.Len(t, projects.Targets, 1)
	require.Equal(t, f.gammaProject.String(), projects.Targets[0].ID)
	require.Equal(t, "org_rev_b", projects.Targets[0].OrganizationID)
	require.Equal(t, "Rev B", projects.Targets[0].OrganizationName)
	require.True(t, projects.Targets[0].Internal, "a project of the staff organization is internal")
	require.Equal(t, int64(1), projects.Targets[0].LiveKeyCount)

	byID, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "project", Q: new(f.alphaProject.String()), Limit: 20})
	require.NoError(t, err)
	require.Len(t, byID.Targets, 1)
	require.Equal(t, int64(2), byID.Targets[0].LiveKeyCount)
	require.False(t, byID.Targets[0].Internal)

	// Underscores in a pasted ID are literal, not LIKE wildcards.
	none, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "organization", Q: new("org_rev_"), Limit: 20})
	require.NoError(t, err)
	require.Empty(t, none.Targets)
}

// With no search term the picker browses, so targets without a live key are
// left out; a term still finds them.
func TestSearchAPIKeyRevocationTargets_BrowsingListsOnlyTargetsWithLiveKeys(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	f := seedRevocationFixture(t, ctx, conn)
	seedOrg(t, ctx, conn, orgFixture{id: "org_rev_empty", name: "Rev Empty", slug: "rev-empty"})
	idle := seedProject(t, ctx, conn, "org_rev_a", "idle")

	ids := func(targets []*gen.AdminAPIKeyRevocationTarget) []string {
		out := make([]string, 0, len(targets))
		for _, target := range targets {
			out = append(out, target.ID)
		}
		return out
	}

	orgs, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "organization", Q: nil, Limit: 100})
	require.NoError(t, err)
	require.Contains(t, ids(orgs.Targets), "org_rev_a")
	require.NotContains(t, ids(orgs.Targets), "org_rev_empty")
	for _, target := range orgs.Targets {
		require.Positive(t, target.LiveKeyCount, target.ID)
	}

	blank, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "organization", Q: new("  "), Limit: 100})
	require.NoError(t, err)
	require.NotContains(t, ids(blank.Targets), "org_rev_empty", "a blank term browses too")

	found, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "organization", Q: new("rev empty"), Limit: 100})
	require.NoError(t, err)
	require.Equal(t, []string{"org_rev_empty"}, ids(found.Targets))
	require.Zero(t, found.Targets[0].LiveKeyCount)

	projects, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "project", Q: nil, Limit: 100})
	require.NoError(t, err)
	require.Contains(t, ids(projects.Targets), f.alphaProject.String())
	require.NotContains(t, ids(projects.Targets), idle.String())

	idleFound, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "project", Q: new(idle.String()), Limit: 100})
	require.NoError(t, err)
	require.Equal(t, []string{idle.String()}, ids(idleFound.Targets))
}

// A deep link names an organization by slug; the exact slug ranks ahead of
// organizations that only contain it, so a small limit still finds it.
func TestSearchAPIKeyRevocationTargets_RanksAnExactSlugFirst(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	seedRevocationFixture(t, ctx, conn)
	seedOrg(t, ctx, conn, orgFixture{id: "org_rev_b_fan", name: "Aardvark", slug: "rev-b-aardvark"})

	orgs, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "organization", Q: new("rev-b"), Limit: 1})
	require.NoError(t, err)
	require.Len(t, orgs.Targets, 1)
	require.Equal(t, "org_rev_b", orgs.Targets[0].ID)

	// An exact ID still beats another organization whose slug equals it.
	seedOrg(t, ctx, conn, orgFixture{id: "org_aa_slug_twin", name: "Aa Twin", slug: "org_rev_a"})
	byID, err := svc.SearchAPIKeyRevocationTargets(ctx, &gen.SearchAPIKeyRevocationTargetsPayload{Scope: "organization", Q: new("org_rev_a"), Limit: 1})
	require.NoError(t, err)
	require.Len(t, byID.Targets, 1)
	require.Equal(t, "org_rev_a", byID.Targets[0].ID)
}

// A key looked up by ID or value has no target chip, so each previewed key
// says whether its organization is the staff organization.
func TestPreviewAPIKeyRevocation_MarksKeysOfTheStaffOrganizationInternal(t *testing.T) {
	t.Parallel()
	ctx, svc, conn := newTestAdminService(t)
	f := seedRevocationFixture(t, ctx, conn)
	svc.staffOrg = staff.NewOrganization("org_rev_b")

	internal := map[string]bool{}
	for _, name := range []string{"alpha-1", "gamma-1"} {
		preview, err := svc.PreviewAPIKeyRevocation(ctx, &gen.PreviewAPIKeyRevocationPayload{Scope: "key", Values: keyIDs(f, name)})
		require.NoError(t, err)
		require.Len(t, preview.Keys, 1)
		internal[preview.Keys[0].Name] = preview.Keys[0].OrganizationInternal
	}
	require.Equal(t, map[string]bool{"alpha-1": false, "gamma-1": true}, internal)
}
