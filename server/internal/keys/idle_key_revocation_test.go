package keys_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	litellmrepo "github.com/speakeasy-api/gram/server/internal/litellm/repo"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const day = 24 * time.Hour

// idleKeyFixtures creates keys in the test organization and backdates them.
type idleKeyFixtures struct {
	t  *testing.T
	ti *testInstance
}

func (f idleKeyFixtures) setActivity(ctx context.Context, id uuid.UUID, age time.Duration, lastUsed *time.Duration) {
	f.t.Helper()
	lastAccessed := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	if lastUsed != nil {
		lastAccessed = pgtype.Timestamptz{Time: time.Now().Add(-*lastUsed), InfinityModifier: pgtype.Finite, Valid: true}
	}
	require.NoError(f.t, testrepo.New(f.ti.conn).SetAPIKeyActivityFixture(ctx, testrepo.SetAPIKeyActivityFixtureParams{
		CreatedAt:      pgtype.Timestamptz{Time: time.Now().Add(-age), InfinityModifier: pgtype.Finite, Valid: true},
		LastAccessedAt: lastAccessed,
		ID:             id,
	}))
}

// legacy creates an ordinary key with one policy grant.
func (f idleKeyFixtures) legacy(ctx context.Context, name string, age time.Duration, lastUsed *time.Duration) uuid.UUID {
	f.t.Helper()
	return f.legacyWithPrefix(ctx, name, "gram_local_"+name[:3], age, lastUsed)
}

// legacyWithPrefix creates an ordinary key with one policy grant and the given
// key_prefix, which plugin provenance is checked against.
func (f idleKeyFixtures) legacyWithPrefix(ctx context.Context, name, keyPrefix string, age time.Duration, lastUsed *time.Duration) uuid.UUID {
	f.t.Helper()
	authCtx := testAuthContext(f.t, ctx)
	key, err := keysrepo.New(f.ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            name,
		KeyPrefix:       keyPrefix,
		KeyHash:         uuid.NewString(),
		Scopes:          []string{"consumer"},
	})
	require.NoError(f.t, err)
	upsertGrant(f.t, ctx, f.ti, urn.NewAPIKeyPrincipal(key.ID), authz.ScopeProjectRead, authCtx.ProjectID.String())
	f.setActivity(ctx, key.ID, age, lastUsed)
	return key.ID
}

// inOrganization creates an ordinary key, never used, in another organization.
func (f idleKeyFixtures) inOrganization(ctx context.Context, organizationID, name string, age time.Duration) uuid.UUID {
	f.t.Helper()
	key, err := keysrepo.New(f.ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  organizationID,
		ProjectID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CreatedByUserID: testAuthContext(f.t, ctx).UserID,
		Name:            name,
		KeyPrefix:       "gram_local_" + name[:3],
		KeyHash:         uuid.NewString(),
		Scopes:          []string{"consumer"},
	})
	require.NoError(f.t, err)
	f.setActivity(ctx, key.ID, age, nil)
	return key.ID
}

// agent creates an agent key that expires after expiresIn.
func (f idleKeyFixtures) agent(ctx context.Context, name string, agentID, projectID uuid.UUID, expiresIn time.Duration, age time.Duration) uuid.UUID {
	f.t.Helper()
	payload := agentKeyPayload(agentID, projectID)
	payload.Name = name
	payload.ExpiresAt = new(time.Now().Add(expiresIn).UTC().Format(time.RFC3339))
	created, err := f.ti.service.CreateKey(ctx, payload)
	require.NoError(f.t, err)
	id, err := uuid.Parse(created.ID)
	require.NoError(f.t, err)
	f.setActivity(ctx, id, age, nil)
	return id
}

// onPlan puts an organization on the given plan.
func (f idleKeyFixtures) onPlan(ctx context.Context, organizationID, accountType string) {
	f.t.Helper()
	require.NoError(f.t, testrepo.New(f.ti.conn).SetOrganizationAccountTypeFixture(ctx, testrepo.SetOrganizationAccountTypeFixtureParams{
		GramAccountType: accountType,
		OrganizationID:  organizationID,
	}))
}

func (f idleKeyFixtures) deleted(ctx context.Context, id uuid.UUID) bool {
	f.t.Helper()
	return f.deletedIn(ctx, testAuthContext(f.t, ctx).ActiveOrganizationID, id)
}

func (f idleKeyFixtures) deletedIn(ctx context.Context, organizationID string, id uuid.UUID) bool {
	f.t.Helper()
	key, err := keysrepo.New(f.ti.conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: id, OrganizationID: organizationID})
	require.NoError(f.t, err)
	return key.Deleted
}

func newIdleKeyRevocation(t *testing.T, ti *testInstance, flags feature.Provider) keys.IdleAPIKeyRevocation {
	t.Helper()
	return keys.IdleAPIKeyRevocation{
		DB:           ti.conn,
		Audit:        audit.NewLogger(),
		Flags:        flags,
		Logger:       testenv.NewLogger(t),
		Billing:      noCustomerTier{},
		PageSize:     2,
		TimeBudget:   time.Minute,
		ReportBudget: time.Minute,
		Now:          nil,
	}
}

// flipFlags reads the dry-run kill switch as off for the first offFor
// evaluations of each organization only, then as on, as if an operator
// switched the organization to a dry run mid-run. On evaluation number onCall
// it runs then, which a test uses to move a clock.
type flipFlags struct {
	feature.InMemory
	offFor int
	onCall int
	then   func()
	calls  map[string]int
}

func newFlipFlags(offFor int) *flipFlags {
	return &flipFlags{InMemory: feature.InMemory{}, offFor: offFor, onCall: 0, then: nil, calls: map[string]int{}}
}

// HasFlagDefinition reports the switch as defined, so every check evaluates
// it.
func (f *flipFlags) HasFlagDefinition(context.Context, feature.Flag) (feature.FlagDefinition, error) {
	return feature.FlagDefinition{Defined: true, ConfirmedAt: time.Now(), Generation: 0}, nil
}

func (f *flipFlags) EvaluateFlagLocal(_ context.Context, _ feature.Flag, distinctID string, _, _ map[string]string) (feature.Evaluation, error) {
	f.calls[distinctID]++
	if f.calls[distinctID] == f.onCall {
		f.then()
	}
	if f.calls[distinctID] > f.offFor {
		return feature.EvaluationEnabled, nil
	}
	return feature.EvaluationDisabled, nil
}

// staleFlags serves flags from definitions last confirmed at a fixed time,
// or from definitions never confirmed when known is false.
type staleFlags struct {
	feature.InMemory
	confirmedAt time.Time
	known       bool
}

func (f *staleFlags) HasFlagDefinition(ctx context.Context, flag feature.Flag) (feature.FlagDefinition, error) {
	if !f.known {
		return feature.FlagDefinition{}, errors.New("feature flag definitions are not confirmed")
	}
	definition, err := f.InMemory.HasFlagDefinition(ctx, flag)
	if err != nil {
		return feature.FlagDefinition{}, fmt.Errorf("read in-memory definitions: %w", err)
	}
	definition.ConfirmedAt = f.confirmedAt
	return definition, nil
}

// scriptedFlags serves fresh definitions that answer the definition lookup and
// the local evaluation as scripted.
type scriptedFlags struct {
	feature.InMemory
	defined       bool
	definedErr    error
	evaluation    feature.Evaluation
	evaluationErr error
}

func (f *scriptedFlags) HasFlagDefinition(context.Context, feature.Flag) (feature.FlagDefinition, error) {
	return feature.FlagDefinition{Defined: f.defined, ConfirmedAt: time.Now(), Generation: 0}, f.definedErr
}

func (f *scriptedFlags) EvaluateFlagLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (feature.Evaluation, error) {
	return f.evaluation, f.evaluationErr
}

// reinstallingFlags reads the switch as defined and off, but installs new
// definitions between every lookup, as a PostHog refresh landing while the
// switch is evaluated does.
type reinstallingFlags struct {
	feature.InMemory
	generation uint64
}

func (f *reinstallingFlags) HasFlagDefinition(context.Context, feature.Flag) (feature.FlagDefinition, error) {
	f.generation++
	return feature.FlagDefinition{Defined: true, ConfirmedAt: time.Now(), Generation: f.generation}, nil
}

func (f *reinstallingFlags) EvaluateFlagLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (feature.Evaluation, error) {
	return feature.EvaluationDisabled, nil
}

// expiringFlags reads the switch as defined and off from one install whose
// confirmation is fresh on the first lookup and past the limit on the next,
// as if it aged out while the switch was evaluated.
type expiringFlags struct {
	feature.InMemory
	lookups int
}

func (f *expiringFlags) HasFlagDefinition(context.Context, feature.Flag) (feature.FlagDefinition, error) {
	f.lookups++
	confirmedAt := time.Now().Add(-keys.IdleAPIKeyFlagMaxAge - time.Second)
	if f.lookups%2 == 1 {
		confirmedAt = time.Now()
	}
	return feature.FlagDefinition{Defined: true, ConfirmedAt: confirmedAt, Generation: 1}, nil
}

func (f *expiringFlags) EvaluateFlagLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (feature.Evaluation, error) {
	return feature.EvaluationDisabled, nil
}

// sequencedFlags serves fresh definitions whose lookup of the kill switch
// answers in turn from lookups: nil reads it as cleanly missing, anything
// else fails the lookup. Lookups past the end fail too.
type sequencedFlags struct {
	feature.InMemory
	lookups []error
	calls   int
}

func (f *sequencedFlags) HasFlagDefinition(context.Context, feature.Flag) (feature.FlagDefinition, error) {
	f.calls++
	missing := feature.FlagDefinition{Defined: false, ConfirmedAt: time.Now(), Generation: 0}
	if f.calls > len(f.lookups) {
		return missing, errors.New("no scripted lookup left")
	}
	return missing, f.lookups[f.calls-1]
}

// boolOnlyFlags exposes only the bool Provider contract, so it has no local
// definitions and cannot report their age.
type boolOnlyFlags struct {
	feature.Provider
}

// revokeByDefault leaves the dry-run kill switch missing, which revokes.
func revokeByDefault() *feature.InMemory {
	return &feature.InMemory{}
}

// dryRunFor turns the dry-run kill switch on for the given organizations.
func dryRunFor(organizationIDs ...string) *feature.InMemory {
	var flags feature.InMemory
	for _, organizationID := range organizationIDs {
		flags.SetFlag(feature.FlagIdleAPIKeyRevocationDryRun, organizationID, true)
	}
	return &flags
}

func TestIdleAPIKeyRevocation_SelectionRule(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	authCtx := testAuthContext(t, ctx)
	f := idleKeyFixtures{t: t, ti: ti}
	recent, longAgo := 2*day, 45*day
	f.onPlan(ctx, authCtx.ActiveOrganizationID, "free")

	neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)
	usedLongAgo := f.legacy(ctx, "old-used-long-ago", 90*day, &longAgo)
	usedRecently := f.legacy(ctx, "old-used-recently", 90*day, &recent)
	young := f.legacy(ctx, "young-never-used", 10*day, nil)
	alreadyRevoked := f.legacy(ctx, "old-already-revoked", 90*day, nil)
	_, err := keysrepo.New(ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: alreadyRevoked, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	plugin := f.legacyWithPrefix(ctx, "plugins-hooks-20260101-000000-abcdef", "gram_local_abcde", 90*day, nil)
	claudeWeb := f.legacyWithPrefix(ctx, "plugins-claude-web-hooks-20260101-000000-123456", "gram_local_12345", 90*day, nil)
	userNamedPlugin := f.legacy(ctx, "plugins-my-own-key", 90*day, nil)
	unprovenPlugin := f.legacyWithPrefix(ctx, "plugins-hooks-20260101-000000-fedcba", "gram_local_00000", 90*day, nil)
	litellmManaged := f.legacy(ctx, "litellm-managed", 90*day, nil)
	_, err = litellmrepo.New(ti.conn).CreateLiteLLMInstance(ctx, litellmrepo.CreateLiteLLMInstanceParams{
		ID:              uuid.New(),
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       *authCtx.ProjectID,
		ApiKeyID:        litellmManaged,
		CreatedByUserID: authCtx.UserID,
		Name:            "proxy",
		FailurePosture:  "fail_closed",
	})
	require.NoError(t, err)

	agentID, projectID := createAgentKeyFixture(t, ctx, ti)
	agentExpiresLater := f.agent(ctx, "agent-expires-later", agentID, projectID, 200*day, 60*day)
	agentExpiresSoon := f.agent(ctx, "agent-expires-soon", agentID, projectID, 10*day, 60*day)

	revokesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)

	report, err := newIdleKeyRevocation(t, ti, revokeByDefault()).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 5, DryRun: 0, OutOfTime: false}, report)

	for id, wantDeleted := range map[uuid.UUID]bool{
		neverUsed:         true,
		usedLongAgo:       true,
		usedRecently:      false,
		young:             false,
		alreadyRevoked:    true,
		plugin:            false,
		claudeWeb:         false,
		userNamedPlugin:   true,
		unprovenPlugin:    true,
		litellmManaged:    false,
		agentExpiresLater: true,
		agentExpiresSoon:  false,
	} {
		require.Equal(t, wantDeleted, f.deleted(ctx, id), "key %s", id)
	}

	revokesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Equal(t, revokesBefore+5, revokesAfter, "one entry per revoked key, none for the key revoked earlier")

	entry, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionKeyRevoke, neverUsed.String())
	require.NoError(t, err)
	require.Equal(t, "system", entry.ActorType)
	require.Equal(t, "idle-api-key-revoker", entry.ActorID)
	require.Equal(t, "Revoked automatically after 30 days without use", entry.ActorDisplay)
	require.Contains(t, string(entry.Metadata), string(authz.ScopeProjectRead), "the revoked key's policy is recorded")

	grants, err := accessrepo.New(ti.conn).GetPrincipalGrants(ctx, accessrepo.GetPrincipalGrantsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrns:  []string{urn.NewAPIKeyPrincipal(neverUsed).String(), urn.NewAPIKeyPrincipal(usedLongAgo).String()},
	})
	require.NoError(t, err)
	require.Empty(t, grants, "a revoked key's policy grants go with it")
	kept, err := accessrepo.New(ti.conn).GetPrincipalGrants(ctx, accessrepo.GetPrincipalGrantsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrns:  []string{urn.NewAPIKeyPrincipal(usedRecently).String()},
	})
	require.NoError(t, err)
	require.NotEmpty(t, kept)

	agentEntry, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionKeyRevoke, agentExpiresLater.String())
	require.NoError(t, err)
	require.Contains(t, string(agentEntry.Metadata), "agent:"+agentID.String(), "an agent key's delegated credential is recorded")

	again, err := newIdleKeyRevocation(t, ti, revokeByDefault()).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 0, OutOfTime: false}, again, "a second run finds nothing left to revoke")
}

func TestIdleAPIKeyRevocation_RevokesUnlessTheKillSwitchIsOn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		flags func(organizationID string) feature.Provider
	}{
		{name: "switch missing", flags: func(string) feature.Provider { return revokeByDefault() }},
		{name: "switch off", flags: func(organizationID string) feature.Provider {
			var off feature.InMemory
			off.SetFlag(feature.FlagIdleAPIKeyRevocationDryRun, organizationID, false)
			return &off
		}},
		{name: "switch on for another organization", flags: func(string) feature.Provider { return dryRunFor("org-" + uuid.NewString()) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestKeysService(t)
			f := idleKeyFixtures{t: t, ti: ti}
			idle := f.legacy(ctx, "old-never-used", 60*day, nil)

			report, err := newIdleKeyRevocation(t, ti, tt.flags(testAuthContext(t, ctx).ActiveOrganizationID)).Run(ctx)
			require.NoError(t, err)
			require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report)
			require.True(t, f.deleted(ctx, idle))
		})
	}
}

func TestIdleAPIKeyRevocation_DryRunWhileTheKillSwitchIsOnOrUnreadable(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}
	recent := 2 * day

	idle := f.legacy(ctx, "old-never-used", 60*day, nil)
	used := f.legacy(ctx, "old-used-recently", 60*day, &recent)

	revokesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)

	for name, flags := range map[string]feature.Provider{
		"switch on":                    dryRunFor(testAuthContext(t, ctx).ActiveOrganizationID),
		"definitions unreadable":       &scriptedFlags{InMemory: feature.InMemory{}, defined: false, definedErr: errors.New("no local feature flag definitions"), evaluation: feature.EvaluationDisabled, evaluationErr: nil},
		"evaluation error":             &scriptedFlags{InMemory: feature.InMemory{}, defined: true, definedErr: nil, evaluation: feature.EvaluationIndeterminate, evaluationErr: errors.New("flag provider unavailable")},
		"evaluation undecided":         &scriptedFlags{InMemory: feature.InMemory{}, defined: true, definedErr: nil, evaluation: feature.EvaluationIndeterminate, evaluationErr: nil},
		"provider without definitions": boolOnlyFlags{Provider: revokeByDefault()},
		"definitions reinstalled":      &reinstallingFlags{InMemory: feature.InMemory{}, generation: 0},
		"definitions aged out":         &expiringFlags{InMemory: feature.InMemory{}, lookups: 0},
		"no provider":                  nil,
	} {
		report, err := newIdleKeyRevocation(t, ti, flags).Run(ctx)
		require.NoError(t, err, name)
		require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 1, OutOfTime: false}, report, name)
	}

	require.False(t, f.deleted(ctx, idle), "a dry run never revokes")
	require.False(t, f.deleted(ctx, used))
	revokesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Equal(t, revokesBefore, revokesAfter, "a dry run writes no audit entries")
}

func TestIdleAPIKeyRevocation_FailedLookupBeforeTheWriteRevokesNothing(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	authCtx := testAuthContext(t, ctx)
	f := idleKeyFixtures{t: t, ti: ti}
	idle := f.legacy(ctx, "old-never-used", 60*day, nil)

	// The first lookup finds the switch cleanly missing, so the organization
	// is enforced; the check just before the write then fails transiently.
	flags := &sequencedFlags{InMemory: feature.InMemory{}, lookups: []error{nil, errors.New("flags were not successfully fetched yet")}, calls: 0}
	revokesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)

	report, err := newIdleKeyRevocation(t, ti, flags).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 1, OutOfTime: false}, report)
	require.Equal(t, 2, flags.calls, "the switch is read again before the write")
	require.False(t, f.deleted(ctx, idle))

	grants, err := accessrepo.New(ti.conn).GetPrincipalGrants(ctx, accessrepo.GetPrincipalGrantsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrns:  []string{urn.NewAPIKeyPrincipal(idle).String()},
	})
	require.NoError(t, err)
	require.NotEmpty(t, grants, "the key keeps its policy")
	revokesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Equal(t, revokesBefore, revokesAfter)
}

func TestIdleAPIKeyRevocation_DryRunKeysDoNotUseTheRevocationBudget(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	dryRunOrg := "org-" + uuid.NewString()
	var dryRun []uuid.UUID
	for _, name := range []string{"backlog-a", "backlog-b", "backlog-c"} {
		dryRun = append(dryRun, f.inOrganization(ctx, dryRunOrg, name, 90*day))
	}
	enforcedKey := f.legacy(ctx, "enforced-idle", 60*day, nil)

	report, err := newIdleKeyRevocation(t, ti, dryRunFor(dryRunOrg)).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 3, OutOfTime: false}, report)
	require.True(t, f.deleted(ctx, enforcedKey), "an older dry-run backlog does not hold back an enforcing organization")
	for _, id := range dryRun {
		require.False(t, f.deletedIn(ctx, dryRunOrg, id))
	}
}

func TestIdleAPIKeyRevocation_RevokesEveryIdleKeyInPages(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	// Five keys with a page size of two take three pages in one run.
	var idle []uuid.UUID
	for i, name := range []string{"idle-a", "idle-b", "idle-c", "idle-d", "idle-e"} {
		idle = append(idle, f.legacy(ctx, name, time.Duration(90-i)*day, nil))
	}
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 5, DryRun: 0, OutOfTime: false}, report)
	for _, id := range idle {
		require.True(t, f.deleted(ctx, id), "one run reaches every page")
	}
}

func TestIdleAPIKeyRevocation_RequiresAPositivePageSize(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	idle := f.legacy(ctx, "old-never-used", 60*day, nil)
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	revocation.PageSize = 0

	_, err := revocation.Run(ctx)
	require.Error(t, err)
	require.False(t, f.deleted(ctx, idle))
}

func TestIdleAPIKeyRevocation_DryRunCountsEveryKey(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	f.legacy(ctx, "idle-oldest", 90*day, nil)
	f.legacy(ctx, "idle-middle", 80*day, nil)
	f.legacy(ctx, "idle-newest", 70*day, nil)
	revocation := newIdleKeyRevocation(t, ti, dryRunFor(testAuthContext(t, ctx).ActiveOrganizationID))
	revocation.PageSize = 1

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 3, OutOfTime: false}, report, "every page of dry-run keys is counted")
}

func TestIdleAPIKeyRevocation_StaleFlagDefinitionsMeanADryRun(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	authCtx := testAuthContext(t, ctx)
	f := idleKeyFixtures{t: t, ti: ti}

	idle := f.legacy(ctx, "old-never-used", 60*day, nil)
	staleAt := time.Now().Add(-keys.IdleAPIKeyFlagMaxAge - time.Minute)
	staleOff := &staleFlags{confirmedAt: staleAt, known: true}
	staleOff.SetFlag(feature.FlagIdleAPIKeyRevocationDryRun, authCtx.ActiveOrganizationID, false)
	for name, flags := range map[string]*staleFlags{
		"stale, switch missing": {confirmedAt: staleAt, known: true},
		"stale, switch off":     staleOff,
		"never current":         {confirmedAt: time.Time{}, known: false},
	} {
		report, err := newIdleKeyRevocation(t, ti, flags).Run(ctx)
		require.NoError(t, err, name)
		require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 1, OutOfTime: false}, report, name)
		require.False(t, f.deleted(ctx, idle), name)
	}

	grants, err := accessrepo.New(ti.conn).GetPrincipalGrants(ctx, accessrepo.GetPrincipalGrantsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrns:  []string{urn.NewAPIKeyPrincipal(idle).String()},
	})
	require.NoError(t, err)
	require.NotEmpty(t, grants, "stale definitions leave the key's policy in place")

	fresh := &staleFlags{confirmedAt: time.Now(), known: true}
	report, err := newIdleKeyRevocation(t, ti, fresh).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report, "fresh definitions without the switch revoke")
}

func TestIdleAPIKeyRevocation_RechecksTheKillSwitchBeforeEachWrite(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	authCtx := testAuthContext(t, ctx)
	f := idleKeyFixtures{t: t, ti: ti}

	first := f.legacy(ctx, "idle-first", 90*day, nil)
	second := f.legacy(ctx, "idle-second", 80*day, nil)
	revocation := newIdleKeyRevocation(t, ti, newFlipFlags(2))
	revocation.PageSize = 1

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 1, OutOfTime: false}, report, "the key left behind counts as a dry run")
	require.True(t, f.deleted(ctx, first))
	require.False(t, f.deleted(ctx, second), "a switch to a dry run before the second write revokes nothing more")

	grants, err := accessrepo.New(ti.conn).GetPrincipalGrants(ctx, accessrepo.GetPrincipalGrantsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrns:  []string{urn.NewAPIKeyPrincipal(second).String()},
	})
	require.NoError(t, err)
	require.NotEmpty(t, grants)
}

func TestIdleAPIKeyRevocation_StopsWritingAtTheDeadline(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	first := f.legacy(ctx, "idle-first", 90*day, nil)
	second := f.legacy(ctx, "idle-second", 80*day, nil)
	now := time.Now()
	flags := newFlipFlags(100)
	// The flag check before the second write ends past the deadline.
	flags.onCall, flags.then = 3, func() { now = now.Add(2 * time.Minute) }
	revocation := newIdleKeyRevocation(t, ti, flags)
	revocation.PageSize = 1
	revocation.Now = func() time.Time { return now }

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: true}, report)
	require.True(t, f.deleted(ctx, first))
	require.False(t, f.deleted(ctx, second), "no transaction starts after the deadline")
}

func TestIdleAPIKeyRevocation_StopsAtTheTimeBudget(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	idle := f.legacy(ctx, "old-never-used", 60*day, nil)
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	revocation.TimeBudget = 0

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 0, OutOfTime: true}, report)
	require.False(t, f.deleted(ctx, idle), "the next run picks it up")
}

func TestIdleAPIKeyRevocation_RecountsKeysLeftWhenSwitchedToADryRun(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	first := f.legacy(ctx, "idle-first", 90*day, nil)
	second := f.legacy(ctx, "idle-second", 80*day, nil)
	flags := newFlipFlags(2)
	// Just before the second write, the second key is used and the
	// organization is switched to a dry run.
	usedNow := time.Duration(0)
	flags.onCall, flags.then = 3, func() { f.setActivity(ctx, second, 80*day, &usedNow) }
	revocation := newIdleKeyRevocation(t, ti, flags)
	revocation.PageSize = 1

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report, "a key used meanwhile is not reported as idle")
	require.True(t, f.deleted(ctx, first))
	require.False(t, f.deleted(ctx, second))
}

func TestIdleAPIKeyRevocation_ReportsRevokedKeysWhenReportingRunsOutOfTime(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	first := f.legacy(ctx, "idle-first", 90*day, nil)
	second := f.legacy(ctx, "idle-second", 80*day, nil)
	// The organization is switched to a dry run before the second write,
	// which leaves the second key to be recounted; with no reporting budget
	// the recount is skipped.
	revocation := newIdleKeyRevocation(t, ti, newFlipFlags(2))
	revocation.PageSize = 1
	revocation.ReportBudget = 0

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report, "the committed revocation is reported without the recount")
	require.True(t, f.deleted(ctx, first))
	require.False(t, f.deleted(ctx, second))
}

func TestIdleAPIKeyRevocation_PlanRule(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		accountType string
		internal    bool
		// wantUsedLongAgo reports whether a key last used 45 days ago is
		// revoked; a key never used is always revoked and one used 2 days
		// ago never is.
		wantUsedLongAgo bool
	}{
		{name: "paid organization", accountType: "enterprise", internal: false, wantUsedLongAgo: false},
		{name: "pay as you go organization", accountType: "payg", internal: false, wantUsedLongAgo: false},
		{name: "free organization", accountType: "free", internal: false, wantUsedLongAgo: true},
		{name: "internal organization on a paid plan", accountType: "enterprise", internal: true, wantUsedLongAgo: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestKeysService(t)
			organizationID := testAuthContext(t, ctx).ActiveOrganizationID
			f := idleKeyFixtures{t: t, ti: ti}
			f.onPlan(ctx, organizationID, tt.accountType)
			recent, longAgo := 2*day, 45*day

			neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)
			usedLongAgo := f.legacy(ctx, "old-used-long-ago", 90*day, &longAgo)
			usedRecently := f.legacy(ctx, "old-used-recently", 90*day, &recent)

			revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
			revocation.InternalOrganization = staff.NewOrganization("org-staff-elsewhere")
			if tt.internal {
				revocation.InternalOrganization = staff.NewOrganization(organizationID)
			}

			wantRevoked := 1
			if tt.wantUsedLongAgo {
				wantRevoked = 2
			}
			report, err := revocation.Run(ctx)
			require.NoError(t, err)
			require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: wantRevoked, DryRun: 0, OutOfTime: false}, report)
			require.True(t, f.deleted(ctx, neverUsed), "a key never used is revoked on any plan")
			require.Equal(t, tt.wantUsedLongAgo, f.deleted(ctx, usedLongAgo))
			require.False(t, f.deleted(ctx, usedRecently), "a key used recently is kept on any plan")
		})
	}
}

func TestIdleAPIKeyRevocation_RechecksThePlanBeforeEachWrite(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	organizationID := testAuthContext(t, ctx).ActiveOrganizationID
	f := idleKeyFixtures{t: t, ti: ti}
	f.onPlan(ctx, organizationID, "free")
	longAgo := 45 * day

	usedLongAgo := f.legacy(ctx, "old-used-long-ago", 90*day, &longAgo)
	neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)
	// The organization upgrades after its keys are listed, just before the
	// first write.
	flags := newFlipFlags(10)
	flags.onCall, flags.then = 2, func() { f.onPlan(ctx, organizationID, "enterprise") }

	report, err := newIdleKeyRevocation(t, ti, flags).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report)
	require.False(t, f.deleted(ctx, usedLongAgo), "a used key is kept once its organization pays")
	require.True(t, f.deleted(ctx, neverUsed))
}

// paidTier reports every organization as having bought the pro plan, so the
// billing provider is ahead of the stored plan. Only GetCustomerTier is
// called.
type paidTier struct {
	billing.Repository
}

func (paidTier) GetCustomerTier(context.Context, string) (*billing.Tier, bool, error) {
	tier := billing.TierPro
	return &tier, true, nil
}

// noCustomerTier answers that billing has no plan on record for any
// organization, so the stored plan stands as confirmed.
type noCustomerTier struct {
	billing.Repository
}

func (noCustomerTier) GetCustomerTier(context.Context, string) (*billing.Tier, bool, error) {
	return nil, false, nil
}

// failingTier cannot look up any organization's plan.
type failingTier struct {
	billing.Repository
}

func (failingTier) GetCustomerTier(context.Context, string) (*billing.Tier, bool, error) {
	return nil, false, errors.New("billing unavailable")
}

func TestIdleAPIKeyRevocation_UnconfirmedFreePlanRevokesOnlyNeverUsedKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		billing billing.Repository
	}{
		{name: "billing fails", billing: failingTier{}},
		{name: "no billing", billing: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestKeysService(t)
			organizationID := testAuthContext(t, ctx).ActiveOrganizationID
			f := idleKeyFixtures{t: t, ti: ti}
			f.onPlan(ctx, organizationID, "free")
			longAgo := 45 * day

			usedLongAgo := f.legacy(ctx, "old-used-long-ago", 90*day, &longAgo)
			neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)
			revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
			revocation.Billing = tt.billing

			report, err := revocation.Run(ctx)
			require.NoError(t, err)
			require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report)
			require.True(t, f.deleted(ctx, neverUsed), "a never-used key does not wait on billing")
			require.False(t, f.deleted(ctx, usedLongAgo), "a used key waits until billing confirms the free plan")
		})
	}
}

func TestIdleAPIKeyRevocation_UnconfirmedPlanStillRevokesTheInternalOrganizationsUsedKeys(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	organizationID := testAuthContext(t, ctx).ActiveOrganizationID
	f := idleKeyFixtures{t: t, ti: ti}
	f.onPlan(ctx, organizationID, "free")
	longAgo := 45 * day

	usedLongAgo := f.legacy(ctx, "old-used-long-ago", 90*day, &longAgo)
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	revocation.Billing = failingTier{}
	revocation.InternalOrganization = staff.NewOrganization(organizationID)

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report)
	require.True(t, f.deleted(ctx, usedLongAgo), "the internal organization's used keys go on any plan")
}

func TestIdleAPIKeyRevocation_ReconcilesThePlanBeforeRevoking(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	organizationID := testAuthContext(t, ctx).ActiveOrganizationID
	f := idleKeyFixtures{t: t, ti: ti}
	f.onPlan(ctx, organizationID, "free")
	longAgo := 45 * day

	usedLongAgo := f.legacy(ctx, "old-used-long-ago", 90*day, &longAgo)
	neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	revocation.Billing = paidTier{}

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report)
	require.False(t, f.deleted(ctx, usedLongAgo), "a used key is kept once billing shows the organization pays")
	require.True(t, f.deleted(ctx, neverUsed))
}

func TestIdleAPIKeyRevocation_ReportsTheCapFromKeysEligibleAfterReconciling(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	organizationID := testAuthContext(t, ctx).ActiveOrganizationID
	f := idleKeyFixtures{t: t, ti: ti}
	f.onPlan(ctx, organizationID, "free")
	longAgo := 45 * day

	// Three keys count as idle on the stored free plan, but billing shows a
	// paid plan, under which only the never-used key is idle.
	usedFirst := f.legacy(ctx, "old-used-first", 90*day, &longAgo)
	usedSecond := f.legacy(ctx, "old-used-second", 80*day, &longAgo)
	neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	revocation.Billing = paidTier{}

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 1, DryRun: 0, OutOfTime: false}, report, "only the never-used key is eligible under the paid plan")
	require.True(t, f.deleted(ctx, neverUsed))
	require.False(t, f.deleted(ctx, usedFirst))
	require.False(t, f.deleted(ctx, usedSecond))
}

func TestIdleAPIKeyRevocation_UnconfirmedPlanWaitsWithoutRunningOutOfTime(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	// An organization with no metadata row has no plan to confirm.
	unconfirmed := "org-" + uuid.NewString()
	var keysLeft []uuid.UUID
	for _, name := range []string{"backlog-a", "backlog-b", "backlog-c"} {
		keysLeft = append(keysLeft, f.inOrganization(ctx, unconfirmed, name, 90*day))
	}

	report, err := newIdleKeyRevocation(t, ti, revokeByDefault()).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 0, OutOfTime: false}, report, "a deferred organization does not end the run")
	for _, id := range keysLeft {
		require.False(t, f.deletedIn(ctx, unconfirmed, id))
	}
}

func TestIdleAPIKeyRevocation_DeadlineDuringPlanConfirmationReportsOutOfTime(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}
	neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)

	// With no time budget and no reporting budget, the write context has
	// already expired when the organization's plan is confirmed.
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	clock := time.Now()
	revocation.Now = func() time.Time { return clock }
	revocation.ReportBudget = 0
	revocation.TimeBudget = time.Nanosecond

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 0, OutOfTime: true}, report)
	require.False(t, f.deleted(ctx, neverUsed))
}

func TestIdleAPIKeyRevocation_ReturnsTheActivityCancellation(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}
	neverUsed := f.legacy(ctx, "old-never-used", 60*day, nil)

	// The activity is canceled once the organization is found enforcing,
	// before its plan is confirmed.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	flags := newFlipFlags(10)
	flags.onCall, flags.then = 1, cancel

	_, err := newIdleKeyRevocation(t, ti, flags).Run(runCtx)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, f.deleted(ctx, neverUsed))
}

func TestIdleAPIKeyRevocation_ReturnsTheCancellationOfADryRun(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}
	f.legacy(ctx, "old-never-used", 60*day, nil)
	other := "org-" + uuid.NewString()
	f.inOrganization(ctx, other, "other-never-used", 90*day)

	// The activity is canceled during the first flag lookup, which reads the
	// switch as on, so that organization is counted as a dry run and no other
	// organization's flag is looked up.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	flags := newFlipFlags(0)
	flags.onCall, flags.then = 1, cancel

	_, err := newIdleKeyRevocation(t, ti, flags).Run(runCtx)
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, flags.calls, 1, "no flag lookup after cancellation")
}

// afterIdleKeyListTracer runs then after every ListIdleAPIKeys read
// completes, between the page read and the transaction that would revoke it.
type afterIdleKeyListTracer struct {
	then func()
}

type tracedSQLKey struct{}

func (a afterIdleKeyListTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, tracedSQLKey{}, data.SQL)
}

func (a afterIdleKeyListTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(tracedSQLKey{}).(string)
	if data.Err == nil && strings.Contains(sql, "-- name: ListIdleAPIKeys") {
		a.then()
	}
}

// poolCallingAfterIdleKeyList opens a pool on the test database that runs
// then after each ListIdleAPIKeys read.
func poolCallingAfterIdleKeyList(t *testing.T, ctx context.Context, ti *testInstance, then func()) *pgxpool.Pool {
	t.Helper()
	config := ti.conn.Config().Copy()
	config.ConnConfig.Tracer = afterIdleKeyListTracer{then: then}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func TestIdleAPIKeyRevocation_DryRunSwitchDuringAPageReadRevokesNothingFromIt(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	idle := f.legacy(ctx, "idle", 90*day, nil)
	flags := newFlipFlags(1000)
	revocation := newIdleKeyRevocation(t, ti, flags)
	// The organization is switched to a dry run while its page is read.
	revocation.DB = poolCallingAfterIdleKeyList(t, ctx, ti, func() { flags.offFor = 0 })

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 1, OutOfTime: false}, report)
	require.False(t, f.deleted(ctx, idle), "a page read before the switch is not revoked after it")
}

func TestIdleAPIKeyRevocation_DeadlineDuringAPageReadRevokesNothingFromIt(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	idle := f.legacy(ctx, "idle", 90*day, nil)
	var mu sync.Mutex
	now := time.Now()
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	revocation.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	// The deadline passes while the page is read.
	revocation.DB = poolCallingAfterIdleKeyList(t, ctx, ti, func() {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(2 * time.Minute)
	})

	report, err := revocation.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 0, OutOfTime: true}, report)
	require.False(t, f.deleted(ctx, idle), "no transaction starts after the deadline")
}

// cancelAfterFirstEntry cancels the run after the first entry with message
// is logged and counts every such entry.
type cancelAfterFirstEntry struct {
	message string
	cancel  context.CancelFunc
	entries *atomic.Int32
}

func (c cancelAfterFirstEntry) Enabled(context.Context, slog.Level) bool { return true }

func (c cancelAfterFirstEntry) Handle(_ context.Context, record slog.Record) error {
	if record.Message == c.message && c.entries.Add(1) == 1 {
		c.cancel()
	}
	return nil
}

func (c cancelAfterFirstEntry) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c cancelAfterFirstEntry) WithGroup(string) slog.Handler { return c }

func TestIdleAPIKeyRevocation_StopsLoggingADryRunPageWhenReportingEnds(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	authCtx := testAuthContext(t, ctx)
	f := idleKeyFixtures{t: t, ti: ti}

	f.legacy(ctx, "idle-first", 90*day, nil)
	f.legacy(ctx, "idle-second", 80*day, nil)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var entries atomic.Int32
	revocation := newIdleKeyRevocation(t, ti, dryRunFor(authCtx.ActiveOrganizationID))
	revocation.Logger = slog.New(cancelAfterFirstEntry{message: "idle api key revocation dry run: would revoke key", cancel: cancel, entries: &entries})

	_, err := revocation.Run(runCtx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, int32(1), entries.Load(), "the rest of the page is not logged once reporting has ended")
}

func TestIdleAPIKeyRevocation_ReturnsTheCommittedCountWhenOutOfTimeWhileLogging(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	first := f.legacy(ctx, "idle-first", 90*day, nil)
	second := f.legacy(ctx, "idle-second", 80*day, nil)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var entries atomic.Int32
	revocation := newIdleKeyRevocation(t, ti, revokeByDefault())
	revocation.Logger = slog.New(cancelAfterFirstEntry{message: "revoked idle api key", cancel: cancel, entries: &entries})

	report, err := revocation.Run(runCtx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 2, report.Revoked, "both committed revocations are counted")
	require.Equal(t, int32(1), entries.Load(), "per-key lines stop once the run is out of time")
	require.True(t, f.deleted(ctx, first))
	require.True(t, f.deleted(ctx, second))
}
