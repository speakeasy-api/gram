package access

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestChallenges_CredentialProjectBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newChallengeTestService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID
	projectA := uuid.New()
	projectB := uuid.New()

	challengeA := uuid.NewString()
	challengeB := uuid.NewString()
	challengeOrg := uuid.NewString()
	insertCHChallengeRowInProject(t, ti, orgID, projectA.String(), challengeA, "deny", "user:project-a", "user", "org:admin", "org", orgID, "", nil, nil)
	insertCHChallengeRowInProject(t, ti, orgID, projectB.String(), challengeB, "deny", "user:project-b", "user", "org:admin", "org", orgID, "", nil, nil)
	insertCHChallengeRowInProject(t, ti, orgID, "", challengeOrg, "deny", "user:organization", "user", "org:admin", "org", orgID, "", nil, nil)

	boundCtx := testenv.WithLegacyAPIKey(t, ctx, &projectA)
	unboundCtx := testenv.WithLegacyAPIKey(t, ctx, nil)

	list := func(t *testing.T, keyCtx context.Context, projectID *string, ids []string) ([]string, error) {
		t.Helper()
		result, err := ti.service.ListChallenges(keyCtx, &gen.ListChallengesPayload{ProjectID: projectID, Ids: ids, Limit: 20})
		if err != nil {
			return nil, err
		}
		got := make([]string, 0, len(result.Challenges))
		for _, c := range result.Challenges {
			got = append(got, c.ID)
		}
		return got, nil
	}
	buckets := func(t *testing.T, keyCtx context.Context, projectID *string) ([]string, error) {
		t.Helper()
		result, err := ti.service.ListChallengeBuckets(keyCtx, &gen.ListChallengeBucketsPayload{ProjectID: projectID, Limit: 20})
		if err != nil {
			return nil, err
		}
		got := make([]string, 0, len(result.Buckets))
		for _, b := range result.Buckets {
			got = append(got, b.PrincipalUrn)
		}
		return got, nil
	}

	t.Run("project-bound key sees its own project only", func(t *testing.T) {
		t.Parallel()
		got, err := list(t, boundCtx, nil, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{challengeA}, got)

		got, err = list(t, boundCtx, nil, []string{challengeA, challengeB, challengeOrg})
		require.NoError(t, err)
		require.ElementsMatch(t, []string{challengeA}, got)

		principals, err := buckets(t, boundCtx, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"user:project-a"}, principals)
	})

	t.Run("project-bound key may name its own project in any case", func(t *testing.T) {
		t.Parallel()
		own := strings.ToUpper(projectA.String())
		got, err := list(t, boundCtx, &own, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{challengeA}, got)
		principals, err := buckets(t, boundCtx, &own)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"user:project-a"}, principals)
	})

	t.Run("project-bound key naming another project is refused", func(t *testing.T) {
		t.Parallel()
		other := projectB.String()
		_, err := list(t, boundCtx, &other, nil)
		requireOopsCode(t, err, oops.CodeForbidden)
		_, err = list(t, boundCtx, &other, []string{challengeB})
		requireOopsCode(t, err, oops.CodeForbidden)
		_, err = buckets(t, boundCtx, &other)
		requireOopsCode(t, err, oops.CodeForbidden)
		resolved := true
		_, err = ti.service.ListChallengeBuckets(boundCtx, &gen.ListChallengeBucketsPayload{ProjectID: &other, Resolved: &resolved, Limit: 20})
		requireOopsCode(t, err, oops.CodeForbidden)
	})

	t.Run("organization-wide key sees every project", func(t *testing.T) {
		t.Parallel()
		got, err := list(t, unboundCtx, nil, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{challengeA, challengeB, challengeOrg}, got)

		principals, err := buckets(t, unboundCtx, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"user:project-a", "user:project-b", "user:organization"}, principals)
	})
}

func TestListResourceAudience_CredentialProjectBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID
	serverID := seedMCPServer(t, ctx, ti.conn, orgID)
	serverProject := uuid.MustParse(mcpServerProjectID(t, ctx, ti.conn, orgID, serverID))
	otherProject := seedProject(t, ctx, ti.conn, orgID)

	audience := func(keyCtx context.Context) error {
		_, err := ti.service.ListResourceAudience(keyCtx, &gen.ListResourceAudiencePayload{ResourceKind: "mcp", ResourceID: &serverID})
		return err
	}

	newServerAudience := func(keyCtx context.Context, projectID uuid.UUID) error {
		_, err := ti.service.ListResourceAudience(keyCtx, &gen.ListResourceAudiencePayload{ResourceKind: "mcp", ProjectID: new(projectID.String())})
		return err
	}

	t.Run("project selector", func(t *testing.T) {
		t.Parallel()
		boundCtx := testenv.WithLegacyAPIKey(t, ctx, &serverProject)
		require.NoError(t, newServerAudience(boundCtx, serverProject))
		requireOopsCode(t, newServerAudience(boundCtx, otherProject), oops.CodeNotFound)
		require.NoError(t, newServerAudience(testenv.WithLegacyAPIKey(t, ctx, nil), otherProject))
	})

	t.Run("key bound to the server's project", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, audience(testenv.WithLegacyAPIKey(t, ctx, &serverProject)))
	})

	t.Run("key bound to another project", func(t *testing.T) {
		t.Parallel()
		requireOopsCode(t, audience(testenv.WithLegacyAPIKey(t, ctx, &otherProject)), oops.CodeNotFound)
	})

	t.Run("organization-wide key", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, audience(testenv.WithLegacyAPIKey(t, ctx, nil)))
	})
}
