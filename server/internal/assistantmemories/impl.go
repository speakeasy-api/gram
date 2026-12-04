package assistantmemories

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	gen "github.com/speakeasy-api/gram/server/gen/assistant_memories"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/memory"
	"github.com/speakeasy-api/gram/server/internal/memory/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func requireProjectAuthContext(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	return authCtx, nil
}

// parseNonNilUUID parses a resource ID from a request payload and rejects the
// nil UUID so it fails as a bad request before reaching authorization checks.
func parseNonNilUUID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("parse uuid: %w", err)
	}
	if id == uuid.Nil {
		return uuid.Nil, errors.New("id is the nil uuid")
	}

	return id, nil
}

// loadAuthorizedMemory loads a memory inside the caller's project and checks
// the required per-assistant permission on its owning assistant. Missing or
// orphaned memories fall back to the project-wide assistant check so lookup
// misses do not disclose memory ID existence to callers without project-wide
// assistant access. A refused per-assistant check is answered as a missing
// memory, so a denied lookup and a lookup miss give the same status, denial
// headers and body.
func (s *Service) loadAuthorizedMemory(
	ctx context.Context,
	projectID uuid.UUID,
	memoryID uuid.UUID,
	write bool,
) (repo.GetAssistantMemoryByIDRow, error) {
	projectRef := authz.ProjectIDOf(projectID)
	projectCheck := authz.Assistants(projectRef).Read()
	if write {
		projectCheck = authz.Assistants(projectRef).Write()
	}

	mem, err := s.memory.Get(ctx, projectID, memoryID)
	if err != nil {
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeNotFound {
			return repo.GetAssistantMemoryByIDRow{}, s.memoryNotFound(ctx, projectCheck)
		}
		return repo.GetAssistantMemoryByIDRow{}, fmt.Errorf("load assistant memory: %w", err)
	}

	if !mem.ProjectID.Valid || mem.ProjectID.UUID != projectID {
		return repo.GetAssistantMemoryByIDRow{}, s.memoryNotFound(ctx, projectCheck)
	}

	check := projectCheck
	if mem.AssistantID.Valid && mem.AssistantID.UUID != uuid.Nil {
		assistantRef := authz.Assistant(authz.AssistantIDOf(mem.AssistantID.UUID), projectRef)
		if write {
			check = assistantRef.Write()
		} else {
			check = assistantRef.Read()
		}
	}

	// The owner check is decided silently: it records no access challenge and
	// no denial headers, so only the project-wide fallback, which a missing
	// memory also reaches, reports a refusal.
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), check)
	if err != nil {
		return repo.GetAssistantMemoryByIDRow{}, fmt.Errorf("decide assistant memory access: %w", err)
	}
	if !decision.AllAllowed {
		return repo.GetAssistantMemoryByIDRow{}, s.memoryNotFound(ctx, projectCheck)
	}
	if err := s.authz.Require(ctx, check); err != nil {
		return repo.GetAssistantMemoryByIDRow{}, err
	}

	return mem, nil
}

// memoryNotFound is the answer to a memory lookup that finds no memory the
// caller may see: the project-wide assistant refusal when the caller lacks
// projectCheck, and not found otherwise.
func (s *Service) memoryNotFound(ctx context.Context, projectCheck authz.Check) error {
	if err := s.authz.Require(ctx, projectCheck); err != nil {
		return err
	}
	return oops.E(oops.CodeNotFound, nil, "memory not found")
}

func (s *Service) ListAssistantMemories(ctx context.Context, payload *gen.ListAssistantMemoriesPayload) (*gen.ListAssistantMemoriesResult, error) {
	authCtx, err := requireProjectAuthContext(ctx)
	if err != nil {
		return nil, err
	}

	assistantID, err := parseNonNilUUID(payload.AssistantID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid assistant id").LogWarn(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.Assistant(authz.AssistantIDOf(assistantID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	cursorCreatedAt, cursorID, err := decodeListCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogWarn(ctx, s.logger)
	}

	limit := conv.SafeInt32(payload.Limit)

	result, err := s.memory.List(ctx, *authCtx.ProjectID, memory.ListParams{
		AssistantID:     assistantID,
		Tags:            payload.Tags,
		IncludeDeleted:  payload.IncludeDeleted,
		CursorCreatedAt: cursorCreatedAt,
		CursorID:        cursorID,
		Limit:           limit,
	})
	if err != nil {
		return nil, fmt.Errorf("list assistant memories: %w", err)
	}

	memories := make([]*types.AssistantMemory, 0, len(result.Memories))
	for _, m := range result.Memories {
		memories = append(memories, memoryToView(repo.GetAssistantMemoryByIDRow(m)))
	}

	var nextCursor *string
	if len(result.Memories) == int(limit) && limit > 0 {
		last := result.Memories[len(result.Memories)-1]
		if last.CreatedAt.Valid {
			encoded := encodeListCursor(last.CreatedAt.Time, last.ID)
			nextCursor = &encoded
		}
	}

	return &gen.ListAssistantMemoriesResult{
		Memories:   memories,
		NextCursor: nextCursor,
	}, nil
}

func (s *Service) GetAssistantMemory(ctx context.Context, payload *gen.GetAssistantMemoryPayload) (*types.AssistantMemory, error) {
	authCtx, err := requireProjectAuthContext(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseNonNilUUID(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid memory id").LogWarn(ctx, s.logger)
	}

	mem, err := s.loadAuthorizedMemory(ctx, *authCtx.ProjectID, id, false)
	if err != nil {
		return nil, fmt.Errorf("get assistant memory: %w", err)
	}

	return memoryToView(mem), nil
}

func (s *Service) DeleteAssistantMemory(ctx context.Context, payload *gen.DeleteAssistantMemoryPayload) error {
	authCtx, err := requireProjectAuthContext(ctx)
	if err != nil {
		return err
	}

	id, err := parseNonNilUUID(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid memory id").LogWarn(ctx, s.logger)
	}

	if _, err := s.loadAuthorizedMemory(ctx, *authCtx.ProjectID, id, true); err != nil {
		return fmt.Errorf("delete assistant memory: %w", err)
	}

	if err := s.memory.DeleteByID(ctx, *authCtx.ProjectID, id); err != nil {
		return fmt.Errorf("delete assistant memory: %w", err)
	}

	return nil
}

// encodeListCursor produces a URL-safe base64 cursor of the form
// "<rfc3339nano>|<uuid>" for keyset-based pagination over (created_at, id).
func encodeListCursor(createdAt time.Time, id uuid.UUID) string {
	payload := fmt.Sprintf("%s|%s", createdAt.UTC().Format(time.RFC3339Nano), id.String())
	return base64.RawURLEncoding.EncodeToString([]byte(payload))
}

// decodeListCursor returns the (created_at, id) pair encoded by encodeListCursor.
// A nil pointer or empty string yields (nil, nil, nil) so callers can distinguish
// "no cursor" from "invalid cursor".
func decodeListCursor(cursor *string) (*time.Time, *uuid.UUID, error) {
	if cursor == nil || *cursor == "" {
		return nil, nil, nil
	}

	decoded, err := base64.RawURLEncoding.DecodeString(*cursor)
	if err != nil {
		return nil, nil, fmt.Errorf("decode cursor: %w", err)
	}

	parts := strings.SplitN(string(decoded), "|", 2)
	if len(parts) != 2 {
		return nil, nil, fmt.Errorf("invalid cursor format")
	}

	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return nil, nil, fmt.Errorf("parse cursor timestamp: %w", err)
	}

	id, err := uuid.Parse(parts[1])
	if err != nil {
		return nil, nil, fmt.Errorf("parse cursor id: %w", err)
	}

	return &t, &id, nil
}
