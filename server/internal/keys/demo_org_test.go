package keys_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/keys"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func TestKeysService_DemoOrganizationRefusesKeyMutations(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)

	sessionID := "session-demo-keys"
	email := "visitor@example.com"
	demoCtx := contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID: constants.DemoOrganizationID,
		OrganizationSlug:     "acme-demo",
		UserID:               "user_demo_visitor",
		Email:                &email,
		SessionID:            &sessionID,
		AccountType:          "demo",
	})
	demoCtx = authz.GrantsToContext(demoCtx, authz.DemoScopeGrants())

	for _, tc := range []struct {
		name   string
		scopes []string
	}{
		{name: "producer key", scopes: []string{"producer"}},
		{name: "consumer key", scopes: []string{"consumer"}},
		{name: "hooks key", scopes: []string{"hooks"}},
	} {
		t.Run("create "+tc.name, func(t *testing.T) {
			t.Parallel()

			created, err := ti.service.CreateKey(demoCtx, &gen.CreateKeyPayload{
				Name:   "demo-" + tc.scopes[0],
				Scopes: tc.scopes,
			})
			require.Nil(t, created)
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
			require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
		})
	}

	// Existing keys in the demo organization: an ordinary key and an agent key
	// of a seeded member's agent, so revocation reaches the agent-key branch.
	// Agents must be owned by an organization member, which visitors are not.
	_, err = usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID:          "user_demo_member",
		Email:       "member@example.com",
		DisplayName: "Demo Member",
		PhotoUrl:    conv.ToPGTextEmpty(""),
		Admin:       false,
	})
	require.NoError(t, err)
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText("user_demo_member"),
	})
	require.NoError(t, err)
	ordinary, err := repo.New(ti.conn).CreateAPIKey(ctx, repo.CreateAPIKeyParams{
		OrganizationID:  constants.DemoOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CreatedByUserID: "user_demo_member",
		Name:            "demo-existing-key",
		KeyPrefix:       "gram_demo_exist",
		KeyHash:         "hash-" + uuid.NewString(),
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)
	agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: constants.DemoOrganizationID, OwnerUserID: "user_demo_member", Name: "demo-agent-" + uuid.NewString(),
	})
	require.NoError(t, err)
	agentKey, err := repo.New(ti.conn).CreateAgentAPIKey(ctx, repo.CreateAgentAPIKeyParams{
		OrganizationID:         constants.DemoOrganizationID,
		CreatedByUserID:        "user_demo_member",
		Name:                   "demo-agent-key",
		KeyPrefix:              "gram_demo_agent",
		KeyHash:                "hash-" + uuid.NewString(),
		SubjectUrn:             conv.ToPGText(urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()).String()),
		DelegatedGrants:        []byte("[]"),
		DelegatedGrantsVersion: pgtype.Int4{Int32: 1, Valid: true},
		ExpiresAt:              pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
	})
	require.NoError(t, err)
	ordinaryPrincipal := urn.NewAPIKeyPrincipal(ordinary.ID)
	selectors, err := authz.NewSelector(authz.ScopeProjectRead, authz.WildcardResource).MarshalJSON()
	require.NoError(t, err)
	_, err = accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: constants.DemoOrganizationID, PrincipalUrn: ordinaryPrincipal, Scope: string(authz.ScopeProjectRead), Selectors: selectors,
	})
	require.NoError(t, err)
	grantsBefore, err := accessrepo.New(ti.conn).GetPrincipalGrants(ctx, accessrepo.GetPrincipalGrantsParams{
		OrganizationID: constants.DemoOrganizationID, PrincipalUrns: []string{ordinaryPrincipal.String()},
	})
	require.NoError(t, err)
	require.NotEmpty(t, grantsBefore, "the key starts with a policy grant")

	for _, key := range []struct {
		name string
		id   uuid.UUID
	}{
		{name: "ordinary", id: ordinary.ID},
		{name: "agent", id: agentKey.ID},
	} {
		t.Run("revoke "+key.name+" key", func(t *testing.T) {
			t.Parallel()

			err := ti.service.RevokeKey(demoCtx, &gen.RevokeKeyPayload{ID: key.id.String()})
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		})
	}

	t.Run("update key policy", func(t *testing.T) {
		t.Parallel()

		updated, err := ti.service.UpdateKeyPolicy(demoCtx, &gen.UpdateKeyPolicyPayload{
			ID:           ordinary.ID.String(),
			PolicyGrants: []*gen.APIKeyPolicyGrant{},
		})
		require.Nil(t, updated)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
	})

	// Cleanup runs after the parallel subtests finish, so the query sees every
	// key the refused calls could have written.
	t.Cleanup(func() {
		cleanupCtx := context.WithoutCancel(ctx)
		keys, err := repo.New(ti.conn).ListAPIKeysByOrganization(cleanupCtx, constants.DemoOrganizationID)
		require.NoError(t, err)
		require.Len(t, keys, 1, "only the seeded ordinary key exists; refused creates add none")
		require.Equal(t, ordinary.ID, keys[0].ID)
		for _, id := range []uuid.UUID{ordinary.ID, agentKey.ID} {
			stored, err := repo.New(ti.conn).GetAPIKeyByID(cleanupCtx, repo.GetAPIKeyByIDParams{ID: id, OrganizationID: constants.DemoOrganizationID})
			require.NoError(t, err)
			require.False(t, stored.Deleted, "a refused revocation leaves the key active")
		}
		grantsAfter, err := accessrepo.New(ti.conn).GetPrincipalGrants(cleanupCtx, accessrepo.GetPrincipalGrantsParams{
			OrganizationID: constants.DemoOrganizationID, PrincipalUrns: []string{ordinaryPrincipal.String()},
		})
		require.NoError(t, err)
		require.Equal(t, grantsBefore, grantsAfter, "a refused policy update leaves the key's grants unchanged")
	})
}

func TestKeysService_OrdinaryOrganizationAllowsCreateKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	created, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
		Name:   "ordinary-producer-key",
		Scopes: []string{"producer"},
	})
	require.NoError(t, err)
	require.NotNil(t, created.Key)
	require.Equal(t, "ordinary-producer-key", created.Name)
}
