package triggers_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/triggers"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

func asLegacyProducerKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func seedSecondEnvironment(t *testing.T, ctx context.Context, ti *testInstance, slug string) uuid.UUID {
	t.Helper()

	env, err := environmentsrepo.New(ti.conn).CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: ti.organizationID,
		ProjectID:      ti.projectID,
		Name:           slug,
		Slug:           slug,
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	return env.ID
}

func TestCreateTriggerInstance_EnvironmentAttachmentAuthorization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	projectWrite := authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String())

	// Caller with project:write but no environment:read must be refused.
	writerOnly := authztest.WithExactGrants(t, ctx, projectWrite)
	_, err := ti.service.CreateTriggerInstance(writerOnly, newCreatePayload(ti.environmentID, "no-env-read"))
	requireOopsCode(t, err, oops.CodeForbidden)

	// Legacy producer API key must be refused.
	_, err = ti.service.CreateTriggerInstance(asLegacyProducerKey(t, ctx), newCreatePayload(ti.environmentID, "legacy-key"))
	requireOopsCode(t, err, oops.CodeForbidden)

	items, err := ti.app.ListInstances(ctx, ti.projectID)
	require.NoError(t, err)
	require.Empty(t, items)

	// Caller with project:write and environment:read on that environment succeeds.
	allowed := authztest.WithExactGrants(t, ctx, projectWrite, authz.NewGrant(authz.ScopeEnvironmentRead, ti.environmentID.String()))
	created, err := ti.service.CreateTriggerInstance(allowed, newCreatePayload(ti.environmentID, "allowed"))
	require.NoError(t, err)
	require.Equal(t, ti.environmentID.String(), *created.EnvironmentID)
}

func TestUpdateTriggerInstance_EnvironmentAttachmentAuthorization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	adminCtx := authztest.WithAdminGrants(ctx)
	secondEnvID := seedSecondEnvironment(t, adminCtx, ti, "second-env-"+uuid.NewString()[:8])
	assistantA := createTestAssistant(t, adminCtx, ti, ti.organizationID, ti.projectID)
	assistantB := createTestAssistant(t, adminCtx, ti, ti.organizationID, ti.projectID)

	created, err := ti.service.CreateTriggerInstance(adminCtx, newAssistantCreatePayload(ti.environmentID, assistantA))
	require.NoError(t, err)
	triggerID := uuid.MustParse(created.ID)

	projectWrite := authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String())
	assistantAWrite := authz.NewGrant(authz.ScopeAssistantWrite, assistantA.String())
	assistantBWrite := authz.NewGrant(authz.ScopeAssistantWrite, assistantB.String())

	// Changing environment_id without environment:read on the new environment is refused.
	writerNoEnvRead := authztest.WithExactGrants(t, ctx, projectWrite, assistantAWrite)
	_, err = ti.service.UpdateTriggerInstance(writerNoEnvRead, &gen.UpdateTriggerInstancePayload{
		ID:            created.ID,
		EnvironmentID: conv.PtrEmpty(secondEnvID.String()),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Changing environment_id with a legacy producer key is refused.
	_, err = ti.service.UpdateTriggerInstance(asLegacyProducerKey(t, ctx), &gen.UpdateTriggerInstancePayload{
		ID:            created.ID,
		EnvironmentID: conv.PtrEmpty(secondEnvID.String()),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Retargeting a trigger with an existing environment to a different assistant
	// without environment:read on the attached environment is refused.
	retargetNoEnvRead := authztest.WithExactGrants(t, ctx, projectWrite, assistantAWrite, assistantBWrite)
	_, err = ti.service.UpdateTriggerInstance(retargetNoEnvRead, &gen.UpdateTriggerInstancePayload{
		ID:         created.ID,
		TargetKind: conv.PtrEmpty(bgtriggers.TargetKindAssistant),
		TargetRef:  conv.PtrEmpty(assistantB.String()),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	stored, err := ti.app.GetInstance(adminCtx, ti.projectID, triggerID)
	require.NoError(t, err)
	require.Equal(t, ti.environmentID, stored.EnvironmentID.UUID)
	require.Equal(t, assistantA.String(), stored.TargetRef)

	// With project:write, assistant:write, and environment:read on the new environment, update succeeds.
	allowed := authztest.WithExactGrants(t, ctx, projectWrite, assistantAWrite, authz.NewGrant(authz.ScopeEnvironmentRead, secondEnvID.String()))
	updated, err := ti.service.UpdateTriggerInstance(allowed, &gen.UpdateTriggerInstancePayload{
		ID:            created.ID,
		EnvironmentID: conv.PtrEmpty(secondEnvID.String()),
	})
	require.NoError(t, err)
	require.Equal(t, secondEnvID.String(), *updated.EnvironmentID)

	// Resubmitting the same assistant UUID in uppercase spelling does not count as
	// retargeting and does not require environment:read.
	sameTargetUpper := " " + strings.ToUpper(assistantA.String()) + " "
	renamed, err := ti.service.UpdateTriggerInstance(writerNoEnvRead, &gen.UpdateTriggerInstancePayload{
		ID:         created.ID,
		Name:       conv.PtrEmpty("same-assistant-upper"),
		TargetKind: conv.PtrEmpty(bgtriggers.TargetKindAssistant),
		TargetRef:  &sameTargetUpper,
	})
	require.NoError(t, err)
	require.Equal(t, "same-assistant-upper", renamed.Name)
	require.Equal(t, secondEnvID.String(), *renamed.EnvironmentID)
}

func TestUpdateTriggerInstance_RefusesConcurrentAttachmentRestore(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	adminCtx := authztest.WithAdminGrants(ctx)
	assistantID := createTestAssistant(t, adminCtx, ti, ti.organizationID, ti.projectID)
	secondEnvID := seedSecondEnvironment(t, adminCtx, ti, "concurrent-env-"+uuid.NewString()[:8])

	created, err := ti.service.CreateTriggerInstance(adminCtx, newAssistantCreatePayload(ti.environmentID, assistantID))
	require.NoError(t, err)
	triggerID := uuid.MustParse(created.ID)

	// Hold a row lock on the trigger while an edit without environment:read reads
	// the initial snapshot, then switch the trigger's environment before releasing
	// the lock. The locked BeforeUpdate check rejects the stale snapshot rather
	// than restoring the first environment.
	blockerTx := testenv.BeginTx(t, ctx, ti.conn)
	t.Cleanup(func() { _ = blockerTx.Rollback(context.WithoutCancel(ctx)) })
	blockerPID := testenv.BackendPID(blockerTx)

	_, err = triggerrepo.New(blockerTx).GetTriggerInstanceByIDForUpdate(ctx, triggerrepo.GetTriggerInstanceByIDForUpdateParams{
		ID:        triggerID,
		ProjectID: ti.projectID,
	})
	require.NoError(t, err)

	writerNoEnv := authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()),
		authz.NewGrant(authz.ScopeAssistantWrite, assistantID.String()),
	)

	errCh := make(chan error, 1)
	go func() {
		_, updateErr := ti.service.UpdateTriggerInstance(writerNoEnv, &gen.UpdateTriggerInstancePayload{
			ID:   created.ID,
			Name: conv.PtrEmpty("concurrent-rename"),
		})
		errCh <- updateErr
	}()

	testenv.WaitForBackendsBlockedBy(t, ctx, ti.conn, blockerPID, 1)

	_, err = triggerrepo.New(blockerTx).UpdateTriggerInstance(ctx, triggerrepo.UpdateTriggerInstanceParams{
		Name:                conv.ToPGText(created.Name),
		UpdateEnvironmentID: true,
		EnvironmentID:       uuid.NullUUID{UUID: secondEnvID, Valid: true},
		UpdateAuthClientID:  true,
		AuthClientID:        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TargetKind:          conv.ToPGText(bgtriggers.TargetKindAssistant),
		TargetRef:           conv.ToPGText(assistantID.String()),
		TargetDisplay:       conv.ToPGText(created.TargetDisplay),
		ConfigJson:          []byte(`{}`),
		Status:              conv.ToPGText(bgtriggers.StatusActive),
		ID:                  triggerID,
		ProjectID:           ti.projectID,
	})
	require.NoError(t, err)
	require.NoError(t, blockerTx.Commit(ctx))

	updateErr := <-errCh
	requireOopsCode(t, updateErr, oops.CodeConflict)

	stored, err := ti.app.GetInstance(ctx, ti.projectID, triggerID)
	require.NoError(t, err)
	require.Equal(t, secondEnvID, stored.EnvironmentID.UUID)
	require.Equal(t, created.Name, stored.Name)

	// Explicitly requesting the first environment while the row holds the second
	// requires environment:read on the first environment against the locked row.
	_, err = ti.service.UpdateTriggerInstance(writerNoEnv, &gen.UpdateTriggerInstancePayload{
		ID:            created.ID,
		EnvironmentID: conv.PtrEmpty(ti.environmentID.String()),
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestUpdateTriggerInstance_OmittingTargetRepairsPaddedLegacyReference(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	adminCtx := authztest.WithAdminGrants(ctx)
	assistantID := createTestAssistant(t, adminCtx, ti, ti.organizationID, ti.projectID)
	paddedRef := "  " + assistantID.String() + "  "

	item, err := triggerrepo.New(ti.conn).CreateTriggerInstance(adminCtx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: ti.organizationID,
		ProjectID:      ti.projectID,
		DefinitionSlug: bgtriggers.DefinitionSlugSlack,
		Name:           "legacy-padded-trigger",
		EnvironmentID:  uuid.NullUUID{UUID: ti.environmentID, Valid: true},
		AuthClientID:   uuid.NullUUID{},
		TargetKind:     bgtriggers.TargetKindAssistant,
		TargetRef:      paddedRef,
		TargetDisplay:  "Legacy Assistant",
		ConfigJson:     []byte(`{}`),
		Status:         bgtriggers.StatusActive,
	})
	require.NoError(t, err)

	allowed := authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()),
		authz.NewGrant(authz.ScopeAssistantWrite, assistantID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, ti.environmentID.String()),
	)
	updated, err := ti.service.UpdateTriggerInstance(allowed, &gen.UpdateTriggerInstancePayload{
		ID:   item.ID.String(),
		Name: conv.PtrEmpty("repaired-trigger"),
	})
	require.NoError(t, err)
	require.Equal(t, "repaired-trigger", updated.Name)
	require.Equal(t, assistantID.String(), updated.TargetRef)

	stored, err := ti.app.GetInstance(adminCtx, ti.projectID, item.ID)
	require.NoError(t, err)
	require.Equal(t, assistantID.String(), stored.TargetRef)
}
