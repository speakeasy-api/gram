package triggers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/triggers"
	assistantsrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

func createTestAssistant(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, projectID uuid.UUID) uuid.UUID {
	t.Helper()

	assistant, err := assistantsrepo.New(ti.conn).CreateAssistant(ctx, assistantsrepo.CreateAssistantParams{
		ProjectID:       projectID,
		OrganizationID:  organizationID,
		CreatedByUserID: pgtype.Text{String: "", Valid: false},
		Name:            "Assistant " + uuid.NewString()[:8],
		Model:           "openai/gpt-4o-mini",
		Instructions:    "",
		WarmTtlSeconds:  300,
		MaxConcurrency:  1,
		Status:          "active",
	})
	require.NoError(t, err)
	return assistant.ID
}

// createForeignAssistant seeds an assistant in a separate organization and
// project from the caller's.
func createForeignAssistant(t *testing.T, ctx context.Context, ti *testInstance) uuid.UUID {
	t.Helper()

	orgID := "org-globex-" + uuid.NewString()[:8]
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:             orgID,
		Name:           "Globex",
		Slug:           orgID,
		WorkosID:       pgtype.Text{String: "", Valid: false},
		Whitelisted:    pgtype.Bool{Bool: false, Valid: false},
		CreationSource: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Globex",
		Slug:           "globex-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	return createTestAssistant(t, ctx, ti, orgID, project.ID)
}

func newAssistantCreatePayload(envID uuid.UUID, assistantID uuid.UUID) *gen.CreateTriggerInstancePayload {
	payload := newCreatePayload(envID, "assistant-target")
	payload.TargetKind = bgtriggers.TargetKindAssistant
	payload.TargetRef = assistantID.String()
	payload.TargetDisplay = "Assistant"
	return payload
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()

	var shareableErr *oops.ShareableError
	require.ErrorAs(t, err, &shareableErr)
	require.Equal(t, code, shareableErr.Code)
}

func TestCreateTriggerRejectsAssistantFromAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = authztest.WithAdminGrants(ctx)
	foreign := createForeignAssistant(t, ctx, ti)

	_, err := ti.service.CreateTriggerInstance(ctx, newAssistantCreatePayload(ti.environmentID, foreign))
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "target assistant not found in this project")

	items, err := ti.app.ListInstances(ctx, ti.projectID)
	require.NoError(t, err)
	require.Empty(t, items)
}

func TestCreateTriggerRejectsAssistantFromAnotherProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = authztest.WithAdminGrants(ctx)

	sibling, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Sibling",
		Slug:           "sibling-" + uuid.NewString()[:8],
		OrganizationID: ti.organizationID,
	})
	require.NoError(t, err)
	siblingAssistant := createTestAssistant(t, ctx, ti, ti.organizationID, sibling.ID)

	_, err = ti.service.CreateTriggerInstance(ctx, newAssistantCreatePayload(ti.environmentID, siblingAssistant))
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestCreateTriggerAcceptsAssistantInProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = authztest.WithAdminGrants(ctx)
	own := createTestAssistant(t, ctx, ti, ti.organizationID, ti.projectID)

	result, err := ti.service.CreateTriggerInstance(ctx, newAssistantCreatePayload(ti.environmentID, own))
	require.NoError(t, err)
	require.Equal(t, own.String(), result.TargetRef)
}

func TestUpdateTriggerRejectsRetargetToAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = authztest.WithAdminGrants(ctx)
	foreign := createForeignAssistant(t, ctx, ti)

	created, err := ti.service.CreateTriggerInstance(ctx, newCreatePayload(ti.environmentID, "retarget"))
	require.NoError(t, err)

	_, err = ti.service.UpdateTriggerInstance(ctx, &gen.UpdateTriggerInstancePayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ID:               created.ID,
		Name:             nil,
		EnvironmentID:    nil,
		AuthClientID:     nil,
		TargetKind:       conv.PtrEmpty(bgtriggers.TargetKindAssistant),
		TargetRef:        conv.PtrEmpty(foreign.String()),
		TargetDisplay:    nil,
		Config:           nil,
		Status:           nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)

	stored, err := ti.app.GetInstance(ctx, ti.projectID, uuid.MustParse(created.ID))
	require.NoError(t, err)
	require.Equal(t, bgtriggers.TargetKindNoop, stored.TargetKind)
}

func TestCreateTriggerRequiresAssistantWriteOnTarget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	own := createTestAssistant(t, ctx, ti, ti.organizationID, ti.projectID)
	other := createTestAssistant(t, ctx, ti, ti.organizationID, ti.projectID)
	projectWrite := authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String())

	projectOnlyCtx := authztest.WithExactGrants(t, ctx, projectWrite)
	_, err := ti.service.CreateTriggerInstance(projectOnlyCtx, newAssistantCreatePayload(ti.environmentID, own))
	requireOopsCode(t, err, oops.CodeForbidden)

	otherAssistantCtx := authztest.WithExactGrants(t, ctx, projectWrite, authz.NewGrant(authz.ScopeAssistantWrite, other.String()))
	_, err = ti.service.CreateTriggerInstance(otherAssistantCtx, newAssistantCreatePayload(ti.environmentID, own))
	requireOopsCode(t, err, oops.CodeForbidden)

	ownAssistantCtx := authztest.WithExactGrants(t, ctx, projectWrite, authz.NewGrant(authz.ScopeAssistantWrite, own.String()), authz.NewGrant(authz.ScopeEnvironmentRead, ti.environmentID.String()))
	_, err = ti.service.CreateTriggerInstance(ownAssistantCtx, newAssistantCreatePayload(ti.environmentID, own))
	require.NoError(t, err)
}

func TestResumeTriggerRequiresAssistantWriteOnTarget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	own := createTestAssistant(t, ctx, ti, ti.organizationID, ti.projectID)

	payload := newAssistantCreatePayload(ti.environmentID, own)
	payload.Status = conv.PtrEmpty(bgtriggers.StatusPaused)
	created, err := ti.service.CreateTriggerInstance(authztest.WithAdminGrants(ctx), payload)
	require.NoError(t, err)

	projectWrite := authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String())
	resume := &gen.ResumeTriggerInstancePayload{ID: created.ID, SessionToken: nil, ProjectSlugInput: nil}

	_, err = ti.service.ResumeTriggerInstance(authztest.WithExactGrants(t, ctx, projectWrite), resume)
	requireOopsCode(t, err, oops.CodeForbidden)

	stored, err := ti.app.GetInstance(ctx, ti.projectID, uuid.MustParse(created.ID))
	require.NoError(t, err)
	require.Equal(t, bgtriggers.StatusPaused, stored.Status)

	resumed, err := ti.service.ResumeTriggerInstance(authztest.WithExactGrants(t, ctx, projectWrite, authz.NewGrant(authz.ScopeAssistantWrite, own.String())), resume)
	require.NoError(t, err)
	require.Equal(t, bgtriggers.StatusActive, resumed.Status)
}

func TestCreateTriggerRejectsZeroAssistantID(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	projectWrite := authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String())

	_, err := ti.service.CreateTriggerInstance(authztest.WithExactGrants(t, ctx, projectWrite), newAssistantCreatePayload(ti.environmentID, uuid.Nil))
	requireOopsCode(t, err, oops.CodeBadRequest)
}
