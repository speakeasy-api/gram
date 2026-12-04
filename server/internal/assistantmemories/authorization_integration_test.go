package assistantmemories

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	pgvector_go "github.com/pgvector/pgvector-go"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/assistant_memories"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/memory"
	memrepo "github.com/speakeasy-api/gram/server/internal/memory/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

const testMemoryEmbeddingDimensions = 4000

func TestAssistantMemories_PostgresPerAssistantAndProjectIsolation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "assistant_memories_authz")
	require.NoError(t, err)

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	meterProvider := testenv.NewMeterProvider(t)
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())

	memSvc := memory.NewMemoryService(logger, tracerProvider, meterProvider, conn, nil, audit.NewLogger())
	svc := &Service{
		tracer: tracerProvider.Tracer("test"),
		logger: logger,
		auth:   nil,
		authz:  authzEngine,
		memory: memSvc,
	}

	org1 := "org_" + uuid.NewString()
	org2 := "org_" + uuid.NewString()
	for _, orgID := range []string{org1, org2} {
		_, err := orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
			ID:          orgID,
			Name:        "Test Organization",
			Slug:        orgID,
			WorkosID:    conv.ToPGText(orgID),
			Whitelisted: pgtype.Bool{Bool: false, Valid: false},
		})
		require.NoError(t, err)
	}

	proj1, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Project One",
		Slug:           "project-one",
		OrganizationID: org1,
	})
	require.NoError(t, err)

	proj2, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Project Two",
		Slug:           "project-two",
		OrganizationID: org2,
	})
	require.NoError(t, err)

	createAssistant := func(orgID string, projectID uuid.UUID, name string) uuid.UUID {
		t.Helper()
		row, createErr := assistantrepo.New(conn).CreateAssistant(ctx, assistantrepo.CreateAssistantParams{
			ProjectID:       projectID,
			OrganizationID:  orgID,
			CreatedByUserID: conv.ToPGText("user-owner"),
			Name:            name,
			Model:           "openai/gpt-4o-mini",
			ReasoningEffort: "low",
			Instructions:    "",
			WarmTtlSeconds:  300,
			MaxConcurrency:  1,
			Status:          "active",
		})
		require.NoError(t, createErr)
		return row.ID
	}

	assistantA := createAssistant(org1, proj1.ID, "Assistant A")
	assistantB := createAssistant(org1, proj1.ID, "Assistant B")

	vec := make([]float32, testMemoryEmbeddingDimensions)
	vec[0] = 1

	insertMemory := func(orgID string, projectID, assistantID uuid.UUID, content string) memrepo.InsertAssistantMemoryRow {
		t.Helper()
		row, insertErr := memrepo.New(conn).InsertAssistantMemory(ctx, memrepo.InsertAssistantMemoryParams{
			AssistantID:    assistantID,
			ProjectID:      projectID,
			OrganizationID: orgID,
			Content:        content,
			Embedding:      pgvector_go.NewHalfVector(vec),
			Tags:           []string{"note"},
			OriginThreadID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			OriginChatID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			SupersedesID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		})
		require.NoError(t, insertErr)
		return row
	}

	memA := insertMemory(org1, proj1.ID, assistantA, "assistant A memory")
	memB := insertMemory(org1, proj1.ID, assistantB, "assistant B memory")

	sessionContext := func(orgID string, projectID uuid.UUID, projectSlug string, grants ...authz.Grant) context.Context {
		sessionID := "session-" + uuid.NewString()
		base := contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
			ActiveOrganizationID:  orgID,
			UserID:                "user-member",
			ExternalUserID:        "",
			APIKeyID:              "",
			SessionID:             &sessionID,
			ProjectID:             &projectID,
			OrganizationSlug:      orgID,
			Email:                 nil,
			AccountType:           "enterprise",
			HasActiveSubscription: false,
			Whitelisted:           false,
			ProjectSlug:           &projectSlug,
			APIKeyScopes:          nil,
			IsAdmin:               false,
		})
		return authztest.WithExactGrants(t, base, grants...)
	}

	// Session with project:read and a write grant on assistant A only.
	memberACtx := sessionContext(org1, proj1.ID, proj1.Slug,
		authz.NewGrant(authz.ScopeProjectRead, proj1.ID.String()),
		authz.NewGrant(authz.ScopeAssistantWrite, assistantA.String()),
	)

	// Assistant B operations are refused.
	_, err = svc.ListAssistantMemories(memberACtx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantB.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = svc.GetAssistantMemory(memberACtx, &gen.GetAssistantMemoryPayload{
		ID:               memB.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = svc.DeleteAssistantMemory(memberACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memB.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Passing a cursor referencing assistant B's memory with assistant A's ID
	// never returns assistant B's memory.
	cursorFromB := encodeListCursor(memB.CreatedAt.Time, memB.ID)
	listedWithBCursor, err := svc.ListAssistantMemories(memberACtx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantA.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           &cursorFromB,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	for _, item := range listedWithBCursor.Memories {
		require.Equal(t, assistantA.String(), item.AssistantID)
		require.NotEqual(t, memB.ID.String(), item.ID)
	}

	// Assistant A is accessible for list, get, and delete.
	listedA, err := svc.ListAssistantMemories(memberACtx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantA.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, listedA.Memories, 1)
	require.Equal(t, memA.ID.String(), listedA.Memories[0].ID)

	gotA, err := svc.GetAssistantMemory(memberACtx, &gen.GetAssistantMemoryPayload{
		ID:               memA.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, memA.ID.String(), gotA.ID)

	err = svc.DeleteAssistantMemory(memberACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memA.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	// Deleting an already-deleted memory returns not found for an authorized
	// caller and forbidden for a caller lacking write access to its assistant.
	err = svc.DeleteAssistantMemory(memberACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memA.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	memberBCtx := sessionContext(org1, proj1.ID, proj1.Slug,
		authz.NewGrant(authz.ScopeAssistantWrite, assistantB.String()),
	)
	err = svc.DeleteAssistantMemory(memberBCtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memA.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Verify assistant B's memory is present and not deleted in Postgres.
	adminProj1Ctx := sessionContext(org1, proj1.ID, proj1.Slug,
		authz.NewGrant(authz.ScopeAssistantWrite, authz.WildcardResource),
	)
	gotB, err := svc.GetAssistantMemory(adminProj1Ctx, &gen.GetAssistantMemoryPayload{
		ID:               memB.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Nil(t, gotB.DeletedAt)

	// Cross-project caller acting in project 2 cannot reach project 1's memories.
	outsiderWildcardCtx := sessionContext(org2, proj2.ID, proj2.Slug,
		authz.NewGrant(authz.ScopeAssistantWrite, authz.WildcardResource),
	)
	outsiderListed, err := svc.ListAssistantMemories(outsiderWildcardCtx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantB.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Empty(t, outsiderListed.Memories)

	_, err = svc.GetAssistantMemory(outsiderWildcardCtx, &gen.GetAssistantMemoryPayload{
		ID:               memB.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	err = svc.DeleteAssistantMemory(outsiderWildcardCtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memB.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	// Cross-project caller without a project-wide grant receives forbidden on lookup miss.
	outsiderScopedCtx := sessionContext(org2, proj2.ID, proj2.Slug,
		authz.NewGrant(authz.ScopeAssistantWrite, assistantB.String()),
	)
	_, err = svc.GetAssistantMemory(outsiderScopedCtx, &gen.GetAssistantMemoryPayload{
		ID:               memB.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = svc.DeleteAssistantMemory(outsiderScopedCtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memB.ID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}
