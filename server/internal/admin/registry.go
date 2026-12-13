package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func (s *Service) registryError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var invalid *mcpregistry.InvalidError
	var codeOwned *mcpregistry.CodeOwnedError
	switch {
	case errors.As(err, &codeOwned):
		return oops.E(oops.CodeForbidden, nil, "%s", codeOwned.Error())
	case errors.As(err, &invalid):
		messages := make([]string, 0, len(invalid.Issues))
		for _, issue := range invalid.Issues {
			messages = append(messages, issue.Path+": "+issue.Message)
		}
		return oops.E(oops.CodeInvalid, nil, "%s", strings.Join(messages, "; "))
	case errors.Is(err, mcpregistry.ErrInvalidToken), errors.Is(err, mcpregistry.ErrInvalidCursor), errors.Is(err, mcpregistry.ErrInvalidListOptions):
		return oops.E(oops.CodeBadRequest, nil, "%s", err.Error())
	case errors.Is(err, mcpregistry.ErrNotFound):
		return oops.E(oops.CodeNotFound, nil, "registry entry not found")
	case errors.Is(err, mcpregistry.ErrConflict), errors.Is(err, mcpregistry.ErrEndpointStructureImmutable):
		return oops.E(oops.CodeConflict, nil, "registry mutation conflict")
	default:
		s.logger.ErrorContext(ctx, "registry operation failed", attr.SlogError(err))
		return oops.E(oops.CodeUnexpected, err, "registry operation failed")
	}
}

func registryIssues(issues []mcpregistry.Issue) []*gen.AdminRegistryIssue {
	result := make([]*gen.AdminRegistryIssue, 0, len(issues))
	for _, issue := range issues {
		result = append(result, &gen.AdminRegistryIssue{Path: issue.Path, Message: issue.Message})
	}
	return result
}

func (s *Service) registryEntry(e mcpregistry.Entry, slots []*gen.AdminRegistrySecretSlot) *gen.AdminRegistryEntry {
	codeOwned := s.registry.CheckWritableEntry(e) != nil
	iconsWritable := s.registry.CheckWritableIcons(e) == nil
	return &gen.AdminRegistryEntry{CodeOwned: &codeOwned, IconsWritable: &iconsWritable, ID: e.ID.String(), DataJSON: string(e.Data), Published: e.Published, CreatedAt: e.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: mcpregistry.Token(e), Issues: registryIssues(s.registry.Validate(e.Data)), SecretSlots: slots}
}

// registrySecretSlots reports the secrets the code catalogue declares for
// the entry and whether each is set in this environment. Values are never
// read.
func (s *Service) registrySecretSlots(ctx context.Context, e mcpregistry.Entry) ([]*gen.AdminRegistrySecretSlot, error) {
	statuses, err := s.registry.SecretSlotStatuses(ctx, mcpregistry.RecordName(e.Data))
	if err != nil {
		return nil, fmt.Errorf("read catalogue secret slots: %w", err)
	}
	slots := make([]*gen.AdminRegistrySecretSlot, 0, len(statuses))
	for _, status := range statuses {
		slots = append(slots, &gen.AdminRegistrySecretSlot{Key: status.Key, Description: status.Description, Kind: status.Kind, Issuer: conv.PtrEmpty(status.Issuer), Required: status.Required, Set: status.Set})
	}
	return slots, nil
}

func (s *Service) ListRegistryEntries(ctx context.Context, p *gen.ListRegistryEntriesPayload) (*gen.AdminRegistryPage, error) {
	page, err := s.registry.List(ctx, mcpregistry.ListOptions{Query: conv.PtrValOrEmpty(p.Query, ""), Published: p.Published, Cursor: conv.PtrValOrEmpty(p.Cursor, ""), Limit: conv.PtrValOrEmpty(p.Limit, 0)})
	if err != nil {
		return nil, s.registryError(ctx, err)
	}

	entries := make([]*gen.AdminRegistrySummary, 0, len(page.Entries))
	for _, e := range page.Entries {
		entries = append(entries, &gen.AdminRegistrySummary{ID: e.ID.String(), Name: e.Name, Published: e.Published, UpdatedAt: e.UpdatedAt, Issues: registryIssues(e.Issues)})
	}
	return &gen.AdminRegistryPage{Entries: entries, NextCursor: conv.PtrEmpty(page.NextCursor)}, nil
}

func (s *Service) GetRegistryEntry(ctx context.Context, p *gen.GetRegistryEntryPayload) (*gen.AdminRegistryEntry, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid registry entry id")
	}

	e, err := s.registry.Get(ctx, id)
	if err != nil {
		return nil, s.registryError(ctx, err)
	}
	slots, err := s.registrySecretSlots(ctx, e)
	if err != nil {
		return nil, s.registryError(ctx, err)
	}
	return s.registryEntry(e, slots), nil
}

func (s *Service) registryMutationResult(ctx context.Context, action string, e mcpregistry.Entry, err error) (*gen.AdminRegistryEntry, error) {
	actor, _, _ := adminActor(ctx)
	if err != nil {
		// LogPath masks submitted keys; unexpected causes are logged once by registryError.
		paths := make([]string, 0)
		if invalid, ok := errors.AsType[*mcpregistry.InvalidError](err); ok {
			for _, issue := range invalid.Issues {
				paths = append(paths, mcpregistry.LogPath(issue.Path))
			}
		}
		s.logger.WarnContext(ctx, "registry mutation failed", attr.SlogAuditAction(action), attr.SlogAuthorizationActorID(actor.String()), attr.SlogRegistryInvalidPaths(paths))
		return nil, s.registryError(ctx, err)
	}

	s.logger.InfoContext(ctx, "registry mutation succeeded", attr.SlogAuditAction(action), attr.SlogAuthorizationActorID(actor.String()), attr.SlogRegistryEntryID(e.ID.String()), attr.SlogRegistryUpdatedAt(mcpregistry.Token(e)))
	// The write has committed, so a failed slot read must not report it as
	// failed; the entry is returned without slots instead.
	slots, err := s.registrySecretSlots(ctx, e)
	if err != nil {
		s.logger.WarnContext(ctx, "read catalogue secret slots after registry mutation", attr.SlogError(err))
	}
	return s.registryEntry(e, slots), nil
}

func (s *Service) CreateRegistryEntry(ctx context.Context, p *gen.CreateRegistryEntryPayload) (*gen.AdminRegistryEntry, error) {
	e, err := s.registry.Create(ctx, json.RawMessage(p.DataJSON))
	return s.registryMutationResult(ctx, "create", e, err)
}

func (s *Service) SaveRegistryEntry(ctx context.Context, p *gen.SaveRegistryEntryPayload) (*gen.AdminRegistryEntry, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid registry entry id")
	}
	if _, err := mcpregistry.ParseToken(p.UpdatedAt); err != nil {
		return nil, s.registryError(ctx, err)
	}

	e, err := s.registry.Save(ctx, id, p.UpdatedAt, json.RawMessage(p.DataJSON))
	return s.registryMutationResult(ctx, "save", e, err)
}

func (s *Service) SetRegistryEntryPublished(ctx context.Context, p *gen.SetRegistryEntryPublishedPayload) (*gen.AdminRegistryEntry, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid registry entry id")
	}
	if _, err := mcpregistry.ParseToken(p.UpdatedAt); err != nil {
		return nil, s.registryError(ctx, err)
	}

	e, err := s.registry.SetPublished(ctx, id, p.UpdatedAt, p.Published)
	return s.registryMutationResult(ctx, "set_published", e, err)
}

// IsPublicCatalogIcon validates the restricted staff-agent icon projection.
func (s *Service) IsPublicCatalogIcon(ctx context.Context, icon *mcpregistry.CatalogIcon) bool {
	return s.registry.IsPublicCatalogIcon(ctx, icon)
}
