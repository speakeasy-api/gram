package auth_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"goa.design/goa/v3/security"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

var hooksKeyScheme = &security.APIKeyScheme{
	Name:           constants.KeySecurityScheme,
	Scopes:         []string{},
	RequiredScopes: []string{"hooks"},
}

// createHooksAgentKey issues an org-wide agent key whose agent may read readable.
func createHooksAgentKey(t *testing.T, ctx context.Context, instance *testInstance, readable projectsrepo.Project) string {
	t.Helper()
	userInfo := defaultMockUserInfo()
	organizationID := userInfo.Organizations[0].ID

	agent, err := agentsrepo.New(instance.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: organizationID, OwnerUserID: userInfo.UserID, Name: "Hooks project agent",
	})
	require.NoError(t, err)
	actor := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String())
	seedUserProjectGrant(t, ctx, instance, organizationID, userInfo.UserID, readable.ID.String())
	seedPrincipalProjectGrant(t, ctx, instance, organizationID, actor, readable.ID.String())

	policy, err := runtimepolicy.NewDelegatedPolicy(runtimepolicy.DelegatedPolicyVersion2, []authz.Grant{authz.NewGrant(authz.ScopeProjectRead, readable.ID.String())})
	require.NoError(t, err)
	rawPolicy, err := runtimepolicy.EncodeDelegatedPolicy(runtimepolicy.DelegatedPolicyVersion2, policy)
	require.NoError(t, err)

	key := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(key)
	require.NoError(t, err)
	_, err = keysrepo.New(instance.conn).CreateAgentAPIKey(ctx, keysrepo.CreateAgentAPIKeyParams{
		OrganizationID:         organizationID,
		CreatedByUserID:        userInfo.UserID,
		Name:                   "hooks-agent-key",
		KeyPrefix:              key[:16],
		KeyHash:                keyHash,
		SubjectUrn:             pgtype.Text{String: actor.String(), Valid: true},
		DelegatedGrants:        rawPolicy,
		DelegatedGrantsVersion: pgtype.Int4{Int32: int32(runtimepolicy.DelegatedPolicyVersion2), Valid: true},
		ExpiresAt:              pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	return key
}

func TestAuthorizeAgentHooksKeySelectsReadableProjectSlug(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-readable", "hooks-other")
	key := createHooksAgentKey(t, ctx, instance, projects[0])

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err, "unbound agent keys enter hooks routes")
	scoped, err := instance.authorizer.Authorize(admitted, projects[0].Slug, projectSlugScheme)
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(scoped)
	require.True(t, ok)
	require.Equal(t, projects[0].ID, *authCtx.ProjectID)
}

// Authorize keeps the project:read gate for agent keys on every route that
// uses it. Hooks ingestion resolves its project through
// AuthorizeWithHandlerProjectAccess and RequireHooksIngest instead.
func TestAuthorizeAgentHooksKeyRejectsUnreadableProjectSlug(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-readable", "hooks-other")
	key := createHooksAgentKey(t, ctx, instance, projects[0])

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err)
	_, err = instance.authorizer.Authorize(admitted, projects[1].Slug, projectSlugScheme)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code, "Authorize enforces project:read on the selected project")
}

// AuthorizeWithHandlerProjectAccess resolves a project the agent key may not
// read and leaves the permission decision to the handler.
func TestAuthorizeWithHandlerProjectAccessResolvesUnreadableProjectForAgentKey(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-readable", "hooks-other")
	key := createHooksAgentKey(t, ctx, instance, projects[0])

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err)
	scoped, err := instance.authorizer.AuthorizeWithHandlerProjectAccess(admitted, projects[1].Slug, projectSlugScheme)
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(scoped)
	require.True(t, ok)
	require.Equal(t, projects[1].ID, *authCtx.ProjectID)
}

// Leaving the permission to the handler keeps tenant scoping: a slug outside
// the key's organization is still refused.
func TestAuthorizeWithHandlerProjectAccessRejectsProjectOutsideOrganization(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-readable")
	key := createHooksAgentKey(t, ctx, instance, projects[0])

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err)
	_, err = instance.authorizer.AuthorizeWithHandlerProjectAccess(admitted, "not-in-this-organization", projectSlugScheme)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestRequireHooksIngestAllowsAgentKeyWithHooksGrantOnProject(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-target")
	key := createAgentKeyWithGrants(t, ctx, instance, projectHooksIngestGrant(projects[0]))

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err)
	scoped, err := authorizeHooksIngest(t, instance, admitted, projects[0].Slug)
	require.NoError(t, err, "org:hooks_ingest on the project is enough, with no project:read")
	authCtx, ok := contextvalues.GetAuthContext(scoped)
	require.True(t, ok)
	require.Equal(t, projects[0].ID, *authCtx.ProjectID)
}

func TestRequireHooksIngestRejectsAgentKeyWithHooksGrantOnAnotherProject(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-granted", "hooks-other")
	key := createAgentKeyWithGrants(t, ctx, instance, projectHooksIngestGrant(projects[0]))

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err)
	_, err = authorizeHooksIngest(t, instance, admitted, projects[1].Slug)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestRequireHooksIngestRejectsAgentKeyWithOnlyProjectRead(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-readable")
	key := createHooksAgentKey(t, ctx, instance, projects[0])

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err)
	_, err = authorizeHooksIngest(t, instance, admitted, projects[0].Slug)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code, "project:read does not let a caller send hooks")
}

// Ordinary keys are not evaluated by RBAC yet, so this changes nothing for
// them until they are.
func TestRequireHooksIngestAllowsOrdinaryKey(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-target")
	key := createTestAPIKey(t, ctx, instance, &projects[0].ID)

	admitted, err := instance.authorizer.Authorize(ctx, key, apiKeyScheme)
	require.NoError(t, err)
	_, err = authorizeHooksIngest(t, instance, admitted, projects[0].Slug)
	require.NoError(t, err)
}

func TestRequireHooksIngestKeepsTenantScoping(t *testing.T) {
	t.Parallel()

	ctx, instance, projects := newProjectAccessTest(t, "hooks-target")
	key := createAgentKeyWithGrants(t, ctx, instance, projectHooksIngestGrant(projects[0]))

	admitted, err := instance.authorizer.Authorize(ctx, key, hooksKeyScheme)
	require.NoError(t, err)
	_, err = authorizeHooksIngest(t, instance, admitted, "not-in-this-organization")
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func projectHooksIngestGrant(project projectsrepo.Project) authz.Grant {
	selector := authz.NewSelector(authz.ScopeOrgHooksIngest, project.OrganizationID)
	selector[authz.SelectorKeyProjectID] = project.ID.String()
	return authz.NewGrantWithSelector(authz.ScopeOrgHooksIngest, selector)
}

// createAgentKeyWithGrants issues an org-wide agent key whose agent, owner and
// delegated policy hold exactly grants.
func createAgentKeyWithGrants(t *testing.T, ctx context.Context, instance *testInstance, grants ...authz.Grant) string {
	t.Helper()
	userInfo := defaultMockUserInfo()
	organizationID := userInfo.Organizations[0].ID

	agent, err := agentsrepo.New(instance.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: organizationID, OwnerUserID: userInfo.UserID, Name: "Hooks ingest agent",
	})
	require.NoError(t, err)
	actor := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String())
	for _, principal := range []urn.Principal{actor, urn.NewPrincipal(urn.PrincipalTypeUser, userInfo.UserID)} {
		for _, grant := range grants {
			selectors, err := grant.Selector.MarshalJSON()
			require.NoError(t, err)
			_, err = accessrepo.New(instance.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
				OrganizationID: organizationID,
				PrincipalUrn:   principal,
				Scope:          string(grant.Scope),
				Selectors:      selectors,
			})
			require.NoError(t, err)
		}
	}

	policy, err := runtimepolicy.NewDelegatedPolicy(runtimepolicy.DelegatedPolicyVersion2, grants)
	require.NoError(t, err)
	rawPolicy, err := runtimepolicy.EncodeDelegatedPolicy(runtimepolicy.DelegatedPolicyVersion2, policy)
	require.NoError(t, err)

	key := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(key)
	require.NoError(t, err)
	_, err = keysrepo.New(instance.conn).CreateAgentAPIKey(ctx, keysrepo.CreateAgentAPIKeyParams{
		OrganizationID:         organizationID,
		CreatedByUserID:        userInfo.UserID,
		Name:                   "hooks-ingest-agent-key",
		KeyPrefix:              key[:16],
		KeyHash:                keyHash,
		SubjectUrn:             pgtype.Text{String: actor.String(), Valid: true},
		DelegatedGrants:        rawPolicy,
		DelegatedGrantsVersion: pgtype.Int4{Int32: int32(runtimepolicy.DelegatedPolicyVersion2), Valid: true},
		ExpiresAt:              pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	return key
}

// authorizeHooksIngest resolves the project the way ingestion routes do, then
// requires org:hooks_ingest on it.
func authorizeHooksIngest(t *testing.T, instance *testInstance, ctx context.Context, projectSlug string) (context.Context, error) {
	t.Helper()
	scoped, err := instance.authorizer.AuthorizeWithHandlerProjectAccess(ctx, projectSlug, projectSlugScheme)
	if err != nil {
		return scoped, fmt.Errorf("authorize hooks project: %w", err)
	}
	engine := authz.NewEngine(testenv.NewLogger(t), instance.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient(), authz.EngineOpts{AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential})
	if err := auth.RequireHooksIngest(scoped, engine); err != nil {
		return scoped, fmt.Errorf("require hooks ingest: %w", err)
	}
	return scoped, nil
}
