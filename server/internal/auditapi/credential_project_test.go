package auditapi_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auditlogs"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestAuditService_CredentialProjectBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)
	authCtx := testAuthContext(t, ctx)
	projectA := *authCtx.ProjectID
	projectB := createProject(t, ctx, ti, authCtx.ActiveOrganizationID)

	seed := func(project uuid.NullUUID, actor string) string {
		return insertAuditLog(t, ctx, ti, auditLogSeed{
			organizationID: authCtx.ActiveOrganizationID,
			projectID:      project,
			actorID:        actor,
			actorType:      "user",
			action:         "project:update",
			subjectID:      "subject-" + actor,
			subjectType:    "project",
		}).String()
	}
	logA := seed(uuid.NullUUID{UUID: projectA, Valid: true}, "user:project-a")
	logB := seed(uuid.NullUUID{UUID: projectB.ID, Valid: true}, "user:project-b")
	logOrg := seed(uuid.NullUUID{}, "user:organization")

	boundCtx := testenv.WithLegacyAPIKey(t, ctx, &projectA)
	unboundCtx := testenv.WithLegacyAPIKey(t, ctx, nil)

	list := func(t *testing.T, keyCtx context.Context, projectSlug *string) ([]string, error) {
		t.Helper()
		result, err := ti.service.List(keyCtx, &gen.ListPayload{ProjectSlug: projectSlug})
		if err != nil {
			return nil, fmt.Errorf("list audit logs: %w", err)
		}
		ids := make([]string, 0, len(result.Logs))
		for _, log := range result.Logs {
			ids = append(ids, log.ID)
		}
		return ids, nil
	}
	facetActors := func(t *testing.T, keyCtx context.Context, projectSlug *string) ([]string, error) {
		t.Helper()
		result, err := ti.service.ListFacets(keyCtx, &gen.ListFacetsPayload{ProjectSlug: projectSlug})
		if err != nil {
			return nil, fmt.Errorf("list audit log facets: %w", err)
		}
		actors := make([]string, 0, len(result.Actors))
		for _, actor := range result.Actors {
			actors = append(actors, actor.Value)
		}
		return actors, nil
	}

	t.Run("project-bound key lists its own project only", func(t *testing.T) {
		t.Parallel()
		ids, err := list(t, boundCtx, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{logA}, ids)

		ids, err = list(t, boundCtx, authCtx.ProjectSlug)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{logA}, ids)

		actors, err := facetActors(t, boundCtx, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"user:project-a"}, actors)
	})

	t.Run("project-bound key naming another project is refused", func(t *testing.T) {
		t.Parallel()
		missing := "missing-project"
		for _, slug := range []*string{&projectB.Slug, &missing} {
			_, err := list(t, boundCtx, slug)
			requireCode(t, err, oops.CodeNotFound)
			_, err = facetActors(t, boundCtx, slug)
			requireCode(t, err, oops.CodeNotFound)
		}
	})

	t.Run("organization-wide key lists every project", func(t *testing.T) {
		t.Parallel()
		ids, err := list(t, unboundCtx, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{logA, logB, logOrg}, ids)

		ids, err = list(t, unboundCtx, &projectB.Slug)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{logB}, ids)

		actors, err := facetActors(t, unboundCtx, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"user:project-a", "user:project-b", "user:organization"}, actors)
	})
}

func requireCode(t *testing.T, err error, code oops.Code) {
	t.Helper()
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, code, shareable.Code)
}
