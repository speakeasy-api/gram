package assistantmemories

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/assistant_memories"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/memory"
	"github.com/speakeasy-api/gram/server/internal/memory/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

type fakeMemory struct {
	listFn   func(ctx context.Context, projectID uuid.UUID, params memory.ListParams) (memory.ListResult, error)
	getFn    func(ctx context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error)
	deleteFn func(ctx context.Context, projectID, id uuid.UUID) error
}

func (f *fakeMemory) List(ctx context.Context, projectID uuid.UUID, params memory.ListParams) (memory.ListResult, error) {
	if f.listFn == nil {
		return memory.ListResult{Memories: nil}, nil
	}
	return f.listFn(ctx, projectID, params)
}

func (f *fakeMemory) Get(ctx context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
	if f.getFn == nil {
		return repo.GetAssistantMemoryByIDRow{}, errors.New("get not configured")
	}
	return f.getFn(ctx, projectID, id)
}

func (f *fakeMemory) DeleteByID(ctx context.Context, projectID, id uuid.UUID) error {
	if f.deleteFn == nil {
		return nil
	}
	return f.deleteFn(ctx, projectID, id)
}

type testHarness struct {
	svc       *Service
	mem       *fakeMemory
	projectID uuid.UUID
	orgID     string
}

func newTestHarness(t *testing.T) (*testHarness, context.Context) {
	t.Helper()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)

	mem := &fakeMemory{listFn: nil, getFn: nil, deleteFn: nil}

	authzEngine := authz.NewEngine(logger, nil, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())

	svc := &Service{
		tracer: tracerProvider.Tracer("test"),
		logger: logger,
		auth:   nil,
		authz:  authzEngine,
		memory: mem,
	}

	projectID := uuid.New()
	projectSlug := "project-test"
	orgID := "org-test"
	sessionID := "session-test"

	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID:  orgID,
		UserID:                "user-test",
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

	return &testHarness{
		svc:       svc,
		mem:       mem,
		projectID: projectID,
		orgID:     orgID,
	}, authztest.WithAdminGrants(ctx)
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()

	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, code, oopsErr.Code)
}

func TestListAssistantMemories_MissingAuthContext(t *testing.T) {
	t.Parallel()

	h, _ := newTestHarness(t)

	_, err := h.svc.ListAssistantMemories(t.Context(), &gen.ListAssistantMemoriesPayload{
		AssistantID:      uuid.NewString(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestListAssistantMemories_RBACDenied(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	logger := testenv.NewLogger(t)
	h.svc.authz = authz.NewEngine(logger, nil, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      uuid.NewString(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestListAssistantMemories_InvalidAssistantID(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)

	_, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      "not-a-uuid",
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestListAssistantMemories_HappyPathMapsResultAndCursor(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	assistantID := uuid.New()
	memoryID := uuid.New()
	createdAt := time.Date(2026, 5, 5, 12, 30, 0, 0, time.UTC)

	h.mem.listFn = func(ctx context.Context, projectID uuid.UUID, params memory.ListParams) (memory.ListResult, error) {
		require.Equal(t, h.projectID, projectID)
		require.Equal(t, assistantID, params.AssistantID)
		require.Equal(t, int32(2), params.Limit)
		return memory.ListResult{
			Memories: []repo.ListAssistantMemoriesForAdminRow{
				makeRepoMemory(uuid.New(), assistantID, h.projectID, createdAt.Add(-time.Minute)),
				makeRepoMemory(memoryID, assistantID, h.projectID, createdAt),
			},
		}, nil
	}

	out, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantID.String(),
		Tags:             []string{"foo"},
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            2,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, out.Memories, 2)
	require.Equal(t, memoryID.String(), out.Memories[1].ID)
	require.NotNil(t, out.NextCursor)

	cursorTime, cursorID, decodeErr := decodeListCursor(out.NextCursor)
	require.NoError(t, decodeErr)
	require.NotNil(t, cursorTime)
	require.NotNil(t, cursorID)
	require.True(t, cursorTime.Equal(createdAt))
	require.Equal(t, memoryID, *cursorID)
}

func TestListAssistantMemories_ShortPageOmitsCursor(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	assistantID := uuid.New()

	h.mem.listFn = func(ctx context.Context, projectID uuid.UUID, params memory.ListParams) (memory.ListResult, error) {
		return memory.ListResult{
			Memories: []repo.ListAssistantMemoriesForAdminRow{
				makeRepoMemory(uuid.New(), assistantID, h.projectID, time.Now().UTC()),
			},
		}, nil
	}

	out, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantID.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            10,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, out.Memories, 1)
	require.Nil(t, out.NextCursor)
}

func TestListAssistantMemories_DecodesCursor(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	assistantID := uuid.New()
	cursorTime := time.Date(2026, 5, 5, 10, 0, 0, 0, time.UTC)
	cursorMemID := uuid.New()
	cursor := encodeListCursor(cursorTime, cursorMemID)

	called := false
	h.mem.listFn = func(ctx context.Context, projectID uuid.UUID, params memory.ListParams) (memory.ListResult, error) {
		called = true
		require.NotNil(t, params.CursorCreatedAt)
		require.True(t, params.CursorCreatedAt.Equal(cursorTime))
		require.NotNil(t, params.CursorID)
		require.Equal(t, cursorMemID, *params.CursorID)
		return memory.ListResult{Memories: nil}, nil
	}

	_, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantID.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           &cursor,
		Limit:            10,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.True(t, called)
}

func TestListAssistantMemories_BadCursor(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	bad := "not-base64!!"

	_, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      uuid.NewString(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           &bad,
		Limit:            10,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestGetAssistantMemory_MissingAuthContext(t *testing.T) {
	t.Parallel()

	h, _ := newTestHarness(t)
	_, err := h.svc.GetAssistantMemory(t.Context(), &gen.GetAssistantMemoryPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestGetAssistantMemory_RBACDenied(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	logger := testenv.NewLogger(t)
	h.svc.authz = authz.NewEngine(logger, nil, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	ctx = authztest.WithExactGrants(t, ctx)

	assistantID := uuid.New()
	h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		return repo.GetAssistantMemoryByIDRow(makeRepoMemory(id, assistantID, projectID, time.Now().UTC())), nil
	}

	_, err := h.svc.GetAssistantMemory(ctx, &gen.GetAssistantMemoryPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestGetAssistantMemory_HappyPath(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	assistantID := uuid.New()
	memoryID := uuid.New()
	createdAt := time.Date(2026, 5, 5, 9, 0, 0, 0, time.UTC)

	h.mem.getFn = func(ctx context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		require.Equal(t, h.projectID, projectID)
		require.Equal(t, memoryID, id)
		return repo.GetAssistantMemoryByIDRow(makeRepoMemory(memoryID, assistantID, projectID, createdAt)), nil
	}

	view, err := h.svc.GetAssistantMemory(ctx, &gen.GetAssistantMemoryPayload{
		ID:               memoryID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, memoryID.String(), view.ID)
	require.Equal(t, assistantID.String(), view.AssistantID)
	require.Equal(t, "hello world", view.Content)
	require.Equal(t, []string{"alpha", "beta"}, view.Tags)
}

func TestGetAssistantMemory_PropagatesNotFound(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	notFound := oops.E(oops.CodeNotFound, nil, "memory not found")
	h.mem.getFn = func(ctx context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		return repo.GetAssistantMemoryByIDRow{}, notFound
	}

	_, err := h.svc.GetAssistantMemory(ctx, &gen.GetAssistantMemoryPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestDeleteAssistantMemory_MissingAuthContext(t *testing.T) {
	t.Parallel()

	h, _ := newTestHarness(t)
	err := h.svc.DeleteAssistantMemory(t.Context(), &gen.DeleteAssistantMemoryPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestDeleteAssistantMemory_RBACDenied(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	logger := testenv.NewLogger(t)
	h.svc.authz = authz.NewEngine(logger, nil, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())

	assistantID := uuid.New()
	h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		return repo.GetAssistantMemoryByIDRow(makeRepoMemory(id, assistantID, projectID, time.Now().UTC())), nil
	}

	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectRead, h.projectID.String()))

	err := h.svc.DeleteAssistantMemory(ctx, &gen.DeleteAssistantMemoryPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestDeleteAssistantMemory_HappyPathDelegatesToMemoryService(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	assistantID := uuid.New()
	memoryID := uuid.New()

	h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		require.Equal(t, h.projectID, projectID)
		require.Equal(t, memoryID, id)
		return repo.GetAssistantMemoryByIDRow(makeRepoMemory(id, assistantID, projectID, time.Now().UTC())), nil
	}

	called := false
	h.mem.deleteFn = func(ctx context.Context, projectID, id uuid.UUID) error {
		called = true
		require.Equal(t, h.projectID, projectID)
		require.Equal(t, memoryID, id)
		return nil
	}

	err := h.svc.DeleteAssistantMemory(ctx, &gen.DeleteAssistantMemoryPayload{
		ID:               memoryID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.True(t, called)
}

func TestDeleteAssistantMemory_PropagatesError(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	notFound := oops.E(oops.CodeNotFound, nil, "memory not found")
	h.mem.getFn = func(_ context.Context, _, _ uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		return repo.GetAssistantMemoryByIDRow{}, notFound
	}

	err := h.svc.DeleteAssistantMemory(ctx, &gen.DeleteAssistantMemoryPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestMemoryToView_NullableFields(t *testing.T) {
	t.Parallel()

	id := uuid.New()
	assistantID := uuid.New()
	projectID := uuid.New()
	supersededID := uuid.New()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	rec := repo.GetAssistantMemoryByIDRow{
		ID:             id,
		AssistantID:    uuid.NullUUID{UUID: assistantID, Valid: true},
		ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
		OrganizationID: "org",
		Content:        "content",
		SupersedesID:   uuid.NullUUID{UUID: supersededID, Valid: true},
		SupersededAt:   pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
		ValidAt:        pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
		Tags:           nil,
		OriginThreadID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OriginChatID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CreatedAt:      pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
		UpdatedAt:      pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
		LastAccess:     pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
		DeletedAt:      pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
	}

	v := memoryToView(rec)
	require.Equal(t, id.String(), v.ID)
	require.Equal(t, assistantID.String(), v.AssistantID)
	require.Equal(t, []string{}, v.Tags)
	require.NotNil(t, v.SupersededAt)
	require.NotNil(t, v.SupersedesID)
	require.Equal(t, supersededID.String(), *v.SupersedesID)
	require.Nil(t, v.DeletedAt)
}

func TestAssistantMemories_ProjectGrantsAloneDoNotAuthorize(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)
	assistantID := uuid.New()
	memoryID := uuid.New()

	h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		return repo.GetAssistantMemoryByIDRow(makeRepoMemory(id, assistantID, projectID, time.Now().UTC())), nil
	}

	deleteCalled := false
	h.mem.deleteFn = func(_ context.Context, _, _ uuid.UUID) error {
		deleteCalled = true
		return nil
	}

	ctx = authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeProjectRead, h.projectID.String()),
		authz.NewGrant(authz.ScopeProjectWrite, h.projectID.String()),
	)

	_, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantID.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = h.svc.GetAssistantMemory(ctx, &gen.GetAssistantMemoryPayload{
		ID:               memoryID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = h.svc.DeleteAssistantMemory(ctx, &gen.DeleteAssistantMemoryPayload{
		ID:               memoryID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.False(t, deleteCalled)
}

func TestAssistantMemories_PerAssistantGrantIsolatesAssistants(t *testing.T) {
	t.Parallel()

	h, baseCtx := newTestHarness(t)
	assistantA := uuid.New()
	assistantB := uuid.New()
	memoryA := uuid.New()
	memoryB := uuid.New()
	missingMemory := uuid.New()
	createdAt := time.Date(2026, 5, 5, 12, 0, 0, 0, time.UTC)

	h.mem.listFn = func(_ context.Context, projectID uuid.UUID, params memory.ListParams) (memory.ListResult, error) {
		switch params.AssistantID {
		case assistantA:
			return memory.ListResult{
				Memories: []repo.ListAssistantMemoriesForAdminRow{
					makeRepoMemory(memoryA, assistantA, projectID, createdAt),
				},
			}, nil
		case assistantB:
			return memory.ListResult{
				Memories: []repo.ListAssistantMemoriesForAdminRow{
					makeRepoMemory(memoryB, assistantB, projectID, createdAt),
				},
			}, nil
		default:
			return memory.ListResult{Memories: nil}, nil
		}
	}

	h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		switch id {
		case memoryA:
			return repo.GetAssistantMemoryByIDRow(makeRepoMemory(memoryA, assistantA, projectID, createdAt)), nil
		case memoryB:
			return repo.GetAssistantMemoryByIDRow(makeRepoMemory(memoryB, assistantB, projectID, createdAt)), nil
		default:
			return repo.GetAssistantMemoryByIDRow{}, oops.E(oops.CodeNotFound, nil, "memory not found")
		}
	}

	var deletedIDs []uuid.UUID
	h.mem.deleteFn = func(_ context.Context, _ uuid.UUID, id uuid.UUID) error {
		deletedIDs = append(deletedIDs, id)
		return nil
	}

	// Read grant on assistant A alongside project read/write: allows reading
	// assistant A only, refuses deleting assistant A and any operation on B.
	readACtx := authztest.WithExactGrants(t, baseCtx,
		authz.NewGrant(authz.ScopeProjectRead, h.projectID.String()),
		authz.NewGrant(authz.ScopeProjectWrite, h.projectID.String()),
		authz.NewGrant(authz.ScopeAssistantRead, assistantA.String()),
	)

	listed, err := h.svc.ListAssistantMemories(readACtx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantA.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, listed.Memories, 1)
	require.Equal(t, memoryA.String(), listed.Memories[0].ID)

	got, err := h.svc.GetAssistantMemory(readACtx, &gen.GetAssistantMemoryPayload{
		ID:               memoryA.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, memoryA.String(), got.ID)

	err = h.svc.DeleteAssistantMemory(readACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memoryA.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = h.svc.ListAssistantMemories(readACtx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantB.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = h.svc.GetAssistantMemory(readACtx, &gen.GetAssistantMemoryPayload{
		ID:               memoryB.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = h.svc.DeleteAssistantMemory(readACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memoryB.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Missing memory returns forbidden rather than not found for a scoped caller.
	_, err = h.svc.GetAssistantMemory(readACtx, &gen.GetAssistantMemoryPayload{
		ID:               missingMemory.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Write grant on assistant A alongside project read: allows list, get, and
	// delete on assistant A, while refusing all operations on assistant B.
	writeACtx := authztest.WithExactGrants(t, baseCtx,
		authz.NewGrant(authz.ScopeProjectRead, h.projectID.String()),
		authz.NewGrant(authz.ScopeAssistantWrite, assistantA.String()),
	)

	_, err = h.svc.ListAssistantMemories(writeACtx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantB.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = h.svc.GetAssistantMemory(writeACtx, &gen.GetAssistantMemoryPayload{
		ID:               memoryB.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = h.svc.DeleteAssistantMemory(writeACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memoryB.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = h.svc.DeleteAssistantMemory(writeACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               missingMemory.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = h.svc.DeleteAssistantMemory(writeACtx, &gen.DeleteAssistantMemoryPayload{
		ID:               memoryA.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{memoryA}, deletedIDs)
}

func TestAssistantMemories_BlockedAssistantDenied(t *testing.T) {
	t.Parallel()

	h, baseCtx := newTestHarness(t)
	assistantA := uuid.New()
	assistantB := uuid.New()
	memoryA := uuid.New()
	memoryB := uuid.New()
	createdAt := time.Date(2026, 5, 5, 12, 0, 0, 0, time.UTC)

	h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		switch id {
		case memoryA:
			return repo.GetAssistantMemoryByIDRow(makeRepoMemory(memoryA, assistantA, projectID, createdAt)), nil
		case memoryB:
			return repo.GetAssistantMemoryByIDRow(makeRepoMemory(memoryB, assistantB, projectID, createdAt)), nil
		default:
			return repo.GetAssistantMemoryByIDRow{}, oops.E(oops.CodeNotFound, nil, "memory not found")
		}
	}

	ctx := authztest.WithExactGrants(t, baseCtx,
		authz.NewGrant(authz.ScopeAssistantWrite, authz.WildcardResource),
		authz.NewGrant(authz.ScopeAssistantBlockedRead, assistantB.String()),
	)

	_, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantA.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	_, err = h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      assistantB.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// The caller holds a project-wide grant, so a memory of the blocked
	// assistant is answered the same way as a missing memory.
	_, err = h.svc.GetAssistantMemory(ctx, &gen.GetAssistantMemoryPayload{
		ID:               memoryB.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	err = h.svc.DeleteAssistantMemory(ctx, &gen.DeleteAssistantMemoryPayload{
		ID:               memoryB.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAssistantMemories_OrphanedMemoryRequiresProjectWideAssistantGrant(t *testing.T) {
	t.Parallel()

	h, baseCtx := newTestHarness(t)
	assistantA := uuid.New()
	orphanedID := uuid.New()
	createdAt := time.Date(2026, 5, 5, 12, 0, 0, 0, time.UTC)

	h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		row := repo.GetAssistantMemoryByIDRow(makeRepoMemory(id, uuid.Nil, projectID, createdAt))
		row.AssistantID = uuid.NullUUID{UUID: uuid.Nil, Valid: false}
		return row, nil
	}

	scopedCtx := authztest.WithExactGrants(t, baseCtx,
		authz.NewGrant(authz.ScopeAssistantWrite, assistantA.String()),
	)

	_, err := h.svc.GetAssistantMemory(scopedCtx, &gen.GetAssistantMemoryPayload{
		ID:               orphanedID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = h.svc.DeleteAssistantMemory(scopedCtx, &gen.DeleteAssistantMemoryPayload{
		ID:               orphanedID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	projectWideCtx := authztest.WithExactGrants(t, baseCtx,
		authz.NewGrantWithSelector(authz.ScopeAssistantWrite, authz.Selector{
			authz.SelectorKeyResourceKind: authz.ResourceKindAssistant,
			authz.SelectorKeyResourceID:   authz.WildcardResource,
			authz.SelectorKeyProjectID:    h.projectID.String(),
		}),
	)

	got, err := h.svc.GetAssistantMemory(projectWideCtx, &gen.GetAssistantMemoryPayload{
		ID:               orphanedID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, orphanedID.String(), got.ID)

	err = h.svc.DeleteAssistantMemory(projectWideCtx, &gen.DeleteAssistantMemoryPayload{
		ID:               orphanedID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestAssistantMemories_NilUUIDRejectedAsBadRequest(t *testing.T) {
	t.Parallel()

	h, ctx := newTestHarness(t)

	_, err := h.svc.ListAssistantMemories(ctx, &gen.ListAssistantMemoriesPayload{
		AssistantID:      uuid.Nil.String(),
		Tags:             nil,
		IncludeDeleted:   false,
		Cursor:           nil,
		Limit:            50,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)

	_, err = h.svc.GetAssistantMemory(ctx, &gen.GetAssistantMemoryPayload{
		ID:               uuid.Nil.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)

	err = h.svc.DeleteAssistantMemory(ctx, &gen.DeleteAssistantMemoryPayload{
		ID:               uuid.Nil.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func makeRepoMemory(id, assistantID, projectID uuid.UUID, createdAt time.Time) repo.ListAssistantMemoriesForAdminRow {
	return repo.ListAssistantMemoriesForAdminRow{
		ID:             id,
		AssistantID:    uuid.NullUUID{UUID: assistantID, Valid: true},
		ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
		OrganizationID: "org-test",
		Content:        "hello world",
		SupersedesID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		SupersededAt:   pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		ValidAt:        pgtype.Timestamptz{Time: createdAt, Valid: true, InfinityModifier: pgtype.Finite},
		Tags:           []string{"alpha", "beta"},
		OriginThreadID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OriginChatID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CreatedAt:      pgtype.Timestamptz{Time: createdAt, Valid: true, InfinityModifier: pgtype.Finite},
		UpdatedAt:      pgtype.Timestamptz{Time: createdAt, Valid: true, InfinityModifier: pgtype.Finite},
		LastAccess:     pgtype.Timestamptz{Time: createdAt, Valid: true, InfinityModifier: pgtype.Finite},
		DeletedAt:      pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
	}
}
