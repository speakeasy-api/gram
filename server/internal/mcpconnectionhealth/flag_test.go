package mcpconnectionhealth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func (ti *testInstance) readsWork(t *testing.T, ctx context.Context) {
	t.Helper()
	_, err := ti.service.ListAttempts(ctx, ti.listPayload())
	require.NoError(t, err)
	_, err = ti.service.GetSessionActivity(ctx, &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
}

func (ti *testInstance) readsAreNotFound(t *testing.T, ctx context.Context) {
	t.Helper()
	_, err := ti.service.ListAttempts(ctx, ti.listPayload())
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = ti.service.GetSessionActivity(ctx, &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	requireOopsCode(t, err, oops.CodeNotFound)
}

// asPerson keeps the signed-in session and swaps its email; nil drops it.
func asPerson(t *testing.T, ctx context.Context, email *string) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	person := *authCtx
	person.Email = email
	return contextvalues.SetAuthContext(ctx, &person)
}

// asProducerKey authenticates as an API key created by the signed-in person;
// the key row carries its creator's email.
func asProducerKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID: authCtx.ActiveOrganizationID,
		OrganizationSlug:     authCtx.OrganizationSlug,
		ProjectID:            authCtx.ProjectID,
		ProjectSlug:          authCtx.ProjectSlug,
		UserID:               authCtx.UserID,
		Email:                authCtx.Email,
		APIKeyID:             "key-id",
		APIKeyName:           "producer",
		APIKeyScopes:         []string{"producer"},
	})
}

// check runs one read and reports whether the flag let it through.
func (ti *testInstance) check(t *testing.T, ctx context.Context) bool {
	t.Helper()
	_, err := ti.service.GetSessionActivity(ctx, &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	if err == nil {
		return true
	}
	requireOopsCode(t, err, oops.CodeNotFound)
	return false
}

// requireChecked asserts the local check's identity and whether the
// organization check ran after it.
func (ti *testInstance) requireChecked(t *testing.T, distinctID string, email string, organizationCheck bool) {
	t.Helper()
	local, evaluated := ti.flags.calls()
	require.Equal(t, []flagCall{{distinctID: distinctID, personProperties: map[string]string{"email": email}}}, local)
	if organizationCheck {
		require.Equal(t, []flagCall{{distinctID: ti.org, personProperties: nil}}, evaluated)
	} else {
		require.Empty(t, evaluated)
	}
}

func TestFlag_OnForAPersonByEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.flags.targetPeople("on@example.com")

	ti.readsWork(t, asPerson(t, ctx, new("on@example.com")))
	ti.flags.calls()
	require.True(t, ti.check(t, asPerson(t, ctx, new("on@example.com"))))
	ti.requireChecked(t, "on@example.com", "on@example.com", false)

	ti.readsAreNotFound(t, asPerson(t, ctx, new("off@example.com")))
	ti.flags.calls()
	require.False(t, ti.check(t, asPerson(t, ctx, new("off@example.com"))))
	ti.requireChecked(t, "off@example.com", "off@example.com", true)
}

func TestFlag_MatchesAnEmailWhateverItsCaseOrSpacing(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.flags.targetPeople("on@example.com")

	require.True(t, ti.check(t, asPerson(t, ctx, new("On@Example.COM"))))
	ti.requireChecked(t, "On@Example.COM", "on@example.com", false)
	require.True(t, ti.check(t, asPerson(t, ctx, new("  on@example.com\n"))))
	ti.requireChecked(t, "  on@example.com\n", "on@example.com", false)
}

func TestFlag_OnForTheOrganizationWorksForEveryone(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)

	ti.readsWork(t, asPerson(t, ctx, new("on@example.com")))
	ti.readsWork(t, asPerson(t, ctx, new("off@example.com")))
	ti.readsWork(t, asPerson(t, ctx, nil))

	// Organization flag evaluation admits the API key past the flag gate;
	// project-read endpoints succeed while log-scoped reads require enforced RBAC.
	producerKeyCtx := asProducerKey(t, ctx)
	require.True(t, ti.check(t, producerKeyCtx))
	_, err := ti.service.ListAttempts(producerKeyCtx, ti.listPayload())
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestFlag_WithoutLocalEvaluationTheOrganizationCheckDecidesAsBefore(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.flags.withoutLocalEvaluation()

	require.True(t, ti.check(t, ctx))
	ti.requireChecked(t, *mustEmail(t, ctx), *mustEmail(t, ctx), true)
	require.True(t, ti.check(t, asProducerKey(t, ctx)))
	ti.requireChecked(t, ti.org, "", true)

	ti.flags.targetPeople(*mustEmail(t, ctx))
	_, err := ti.service.GetSessionActivity(ctx, &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	require.ErrorIs(t, err, mcpconnectionhealth.ErrRolloutUnknown, "people cannot be matched without local evaluation, and nothing local confirms off")
}

func TestFlag_AnAPIKeyNeverMatchesAPerson(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.flags.targetPeople(*mustEmail(t, ctx))

	ti.readsWork(t, ctx)
	ti.readsAreNotFound(t, asProducerKey(t, ctx))
	ti.flags.calls()
	require.False(t, ti.check(t, asProducerKey(t, ctx)))
	ti.requireChecked(t, ti.org, "", true)
}

func TestFlag_ASessionWithoutEmailIsEvaluatedAsTheOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.flags.targetPeople("on@example.com")

	require.False(t, ti.check(t, asPerson(t, ctx, nil)))
	ti.requireChecked(t, ti.org, "", true)
	require.False(t, ti.check(t, asPerson(t, ctx, new("  "))))
	ti.requireChecked(t, ti.org, "", true)
}

func TestFlag_AnEvaluationErrorIsNotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.flags.fail(errors.New("flag provider unavailable"))

	ti.readsAreNotFound(t, ctx)
	ti.readsAreNotFound(t, asProducerKey(t, ctx))
}

// The checked-in flags.csv keyed the flag to the local organization; the
// in-memory provider must still open it for sessions and keys either way.
func TestFlag_TheLocalInMemoryProvider(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	for name, key := range map[string]string{"organization row": ti.org, "every caller": feature.AnyDistinctID} {
		flags := &feature.InMemory{}
		flags.SetFlag(feature.FlagMCPConnectionHealth, key, true)
		ti.flags.use(flags)
		require.True(t, ti.check(t, ctx), name)
		require.True(t, ti.check(t, asProducerKey(t, ctx)), name)
	}
}

func mustEmail(t *testing.T, ctx context.Context) *string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.Email)
	return authCtx.Email
}

// asActingFor is a call a marked surface makes for the signed-in person: no
// session, that person as the actor, and their stored email if any.
func asActingFor(t *testing.T, ctx context.Context, surface string, email *string) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	person := &contextvalues.AuthContext{
		ActiveOrganizationID: authCtx.ActiveOrganizationID,
		OrganizationSlug:     authCtx.OrganizationSlug,
		ProjectID:            authCtx.ProjectID,
		ProjectSlug:          authCtx.ProjectSlug,
		UserID:               authCtx.UserID,
		Email:                email,
	}
	ctx = contextvalues.WithAuthenticatedActor(ctx, person, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID))
	return contextvalues.SetActingSurface(ctx, surface)
}

func TestFlag_OnForThePersonAPlatformCallIsFor(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{contextvalues.ActingSurfacePlatformMCP, contextvalues.ActingSurfaceProjectAssistant} {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ti.flags.targetPeople("on@example.com")

			require.True(t, ti.check(t, asActingFor(t, ctx, surface, new("on@example.com"))))
			ti.requireChecked(t, "on@example.com", "on@example.com", false)

			require.False(t, ti.check(t, asActingFor(t, ctx, surface, new("off@example.com"))))
			ti.requireChecked(t, "off@example.com", "off@example.com", true)
		})
	}
}

func TestFlag_APlatformCallWithoutAPersonIsTheOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.flags.targetPeople("on@example.com")
	marked := contextvalues.ActingSurfacePlatformMCP
	person := func() (context.Context, contextvalues.AuthContext) {
		acting := asActingFor(t, ctx, marked, new("on@example.com"))
		authCtx, ok := contextvalues.GetAuthContext(acting)
		require.True(t, ok)
		return acting, *authCtx
	}
	userActor := func(c contextvalues.AuthContext) urn.Principal {
		return urn.NewPrincipal(urn.PrincipalTypeUser, c.UserID)
	}

	cases := map[string]func() context.Context{
		"no stored email": func() context.Context { return asActingFor(t, ctx, marked, nil) },
		"no marked surface": func() context.Context {
			return asActingFor(t, ctx, "", new("on@example.com"))
		},
		"another marked surface": func() context.Context {
			return asActingFor(t, ctx, "admin_mcp", new("on@example.com"))
		},
		"an actor that is not the auth context's user": func() context.Context {
			acting, c := person()
			return contextvalues.WithAuthenticatedActor(acting, &c, urn.NewPrincipal(urn.PrincipalTypeUser, "another-user"))
		},
		"an agent actor": func() context.Context {
			acting, c := person()
			return contextvalues.WithAuthenticatedActor(acting, &c, urn.NewPrincipal(urn.PrincipalTypeAgent, c.UserID))
		},
		"an API key id": func() context.Context {
			acting, c := person()
			c.APIKeyID = "key-id"
			return contextvalues.WithAuthenticatedActor(acting, &c, userActor(c))
		},
		"a legacy API key": func() context.Context {
			return contextvalues.SetActingSurface(asProducerKey(t, ctx), marked)
		},
		"a principal API key": func() context.Context {
			acting, c := person()
			return contextvalues.WithPrincipalAPIKeyAuthorization(acting, &c, userActor(c), contextvalues.PrincipalCredential{AuthorizerUserID: c.UserID})
		},
	}
	for name, build := range cases {
		require.False(t, ti.check(t, build()), name)
		ti.requireChecked(t, ti.org, "", true)
	}
}

func TestFlag_OffIsSwitchedOff(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.flags.targetPeople("on@example.com")

	_, err := ti.service.GetSessionActivity(asPerson(t, ctx, new("off@example.com")), &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	requireOopsCode(t, err, oops.CodeNotFound)
	require.ErrorIs(t, err, mcpconnectionhealth.ErrSwitchedOff)

	_, err = ti.service.GetSessionActivity(asPerson(t, ctx, new("on@example.com")), &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	require.NoError(t, err)
}

func TestFlag_AnUnreadableFlagIsNotSwitchedOff(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.flags.fail(errors.New("flag provider unavailable"))

	_, err := ti.service.GetSessionActivity(ctx, &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	requireOopsCode(t, err, oops.CodeNotFound)
	require.ErrorIs(t, err, mcpconnectionhealth.ErrRolloutUnknown)
	require.NotErrorIs(t, err, mcpconnectionhealth.ErrSwitchedOff)
}

func TestFlag_OffKeepsThePublicNotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.flags.targetPeople("on@example.com")

	_, err := ti.service.GetSessionActivity(asPerson(t, ctx, new("off@example.com")), &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
	shareable, ok := errors.AsType[*oops.ShareableError](err)
	require.True(t, ok)
	require.Equal(t, oops.CodeNotFound, shareable.Code)
	require.Equal(t, oops.CodeNotFound.UserMessage(), shareable.Error())
}

// staleFlags is in-memory flags whose definitions were last confirmed at confirmedAt.
type staleFlags struct {
	*feature.InMemory
	confirmedAt time.Time
}

func (f staleFlags) HasFlagDefinition(ctx context.Context, flag feature.Flag) (feature.FlagDefinition, error) {
	definition, err := f.InMemory.HasFlagDefinition(ctx, flag)
	definition.ConfirmedAt = f.confirmedAt
	return definition, err //nolint:wrapcheck // Test double.
}

// unloadedFlags is in-memory flags on a configured provider whose definitions
// never loaded.
type unloadedFlags struct{ *feature.InMemory }

func (unloadedFlags) HasFlagDefinition(context.Context, feature.Flag) (feature.FlagDefinition, error) {
	return feature.FlagDefinition{}, errors.New("flag definitions are not confirmed")
}

func inMemory(set func(*feature.InMemory)) *feature.InMemory {
	flags := &feature.InMemory{}
	set(flags)
	return flags
}

// TestFlag_TheRolloutRule: on when the person or the organization is on; off
// only when the provider confirms it; unknown for everything else.
func TestFlag_TheRolloutRule(t *testing.T) {
	t.Parallel()
	errUnreadable := errors.New("flag provider unavailable")
	cases := map[string]struct {
		setup func(ti *testInstance, ctx context.Context)
		as    func(t *testing.T, ctx context.Context) context.Context
		want  error
	}{
		"on for the person": {
			setup: func(ti *testInstance, ctx context.Context) { ti.flags.targetPeople(*mustEmail(t, ctx)) },
		},
		"on for the organization": {
			setup: func(*testInstance, context.Context) {},
		},
		"off: the provider is switched off by configuration": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.use(posthog.New(t.Context(), testenv.NewLogger(t), "", "", ""))
			},
			want: mcpconnectionhealth.ErrSwitchedOff,
		},
		"off: default local dev, in-memory flag unset": {
			setup: func(ti *testInstance, _ context.Context) { ti.flags.use(&feature.InMemory{}) },
			want:  mcpconnectionhealth.ErrSwitchedOff,
		},
		"off: in-memory flag false for everyone": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.use(inMemory(func(f *feature.InMemory) { f.SetFlag(feature.FlagMCPConnectionHealth, feature.AnyDistinctID, false) }))
			},
			want: mcpconnectionhealth.ErrSwitchedOff,
		},
		"off: in-memory flag on only for someone else": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.use(inMemory(func(f *feature.InMemory) { f.SetFlag(feature.FlagMCPConnectionHealth, "on@example.com", true) }))
			},
			want: mcpconnectionhealth.ErrSwitchedOff,
		},
		"off: fresh definitions without the flag": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.use(staleFlags{InMemory: &feature.InMemory{}, confirmedAt: time.Now()})
			},
			want: mcpconnectionhealth.ErrSwitchedOff,
		},
		"off: fresh definitions decide it off for the person and the organization": {
			setup: func(ti *testInstance, _ context.Context) { ti.flags.targetPeople("on@example.com") },
			want:  mcpconnectionhealth.ErrSwitchedOff,
		},
		"unknown: an evaluation error": {
			setup: func(ti *testInstance, _ context.Context) { ti.flags.fail(errUnreadable) },
			want:  mcpconnectionhealth.ErrRolloutUnknown,
		},
		"unknown: stale definitions": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.use(staleFlags{InMemory: &feature.InMemory{}, confirmedAt: time.Now().Add(-time.Hour)})
			},
			want: mcpconnectionhealth.ErrRolloutUnknown,
		},
		"unknown: definitions never loaded on a configured provider": {
			setup: func(ti *testInstance, _ context.Context) { ti.flags.use(unloadedFlags{InMemory: &feature.InMemory{}}) },
			want:  mcpconnectionhealth.ErrRolloutUnknown,
		},
		"unknown: remote-only and the organization comes back undecided": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.withoutLocalEvaluation()
				ti.flags.leaveUndecided(flagUndecided{person: false, organization: true})
			},
			as:   asProducerKey,
			want: mcpconnectionhealth.ErrRolloutUnknown,
		},
		"unknown: remote-only and the organization is off": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.withoutLocalEvaluation()
				ti.flags.targetPeople("on@example.com")
			},
			want: mcpconnectionhealth.ErrRolloutUnknown,
		},
		"unknown: the person is undecided locally and the organization is off": {
			setup: func(ti *testInstance, _ context.Context) {
				ti.flags.targetPeople("on@example.com")
				ti.flags.leaveUndecided(flagUndecided{person: true, organization: false})
			},
			as: func(t *testing.T, ctx context.Context) context.Context {
				t.Helper()
				return asPerson(t, ctx, new("person@example.com"))
			},
			want: mcpconnectionhealth.ErrRolloutUnknown,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			tc.setup(ti, ctx)
			if tc.as != nil {
				ctx = tc.as(t, ctx)
			}
			_, err := ti.service.GetSessionActivity(ctx, &gen.GetSessionActivityPayload{UserSessionIssuerID: ti.issuer.String(), From: ti.rangeFrom(), To: ti.rangeTo()})
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			requireOopsCode(t, err, oops.CodeNotFound)
			require.ErrorIs(t, err, tc.want)
		})
	}
}
