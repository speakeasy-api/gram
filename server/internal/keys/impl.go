package keys

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/keys/server"
	gen "github.com/speakeasy-api/gram/server/gen/keys"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizations_repo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	project_repo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type Service struct {
	tracer      trace.Tracer
	logger      *slog.Logger
	db          *pgxpool.Pool
	repo        *repo.Queries
	auth        *auth.Auth
	authz       *authz.Engine
	projectRepo *project_repo.Queries
	orgsRepo    *organizations_repo.Queries
	audit       *audit.Logger
	authorizer  *agentmanagement.Authorizer
	keyPrefix   string
}

var _ gen.Service = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	env string,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
) *Service {
	logger = logger.With(attr.SlogComponent("keys"))

	fullKeyPrefix := auth.APIKeyPrefix(env)
	return &Service{
		tracer:      tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/keys"),
		logger:      logger,
		db:          db,
		repo:        repo.New(db),
		auth:        auth.New(logger, db, sessions, authzEngine),
		authz:       authzEngine,
		projectRepo: project_repo.New(db),
		orgsRepo:    organizations_repo.New(db),
		audit:       auditLogger,
		authorizer:  agentmanagement.NewAuthorizer(authzEngine),
		keyPrefix:   fullKeyPrefix,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) CreateKey(ctx context.Context, payload *gen.CreateKeyPayload) (*gen.Key, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	// API keys persist beyond a time-limited support session, and RBAC cannot
	// gate this because support sessions hold every scope.
	if err := authz.RefuseImpersonatedSession(ctx, "API key creation"); err != nil {
		return nil, err
	}
	// Hooks-only keys are minted with session auth alone, so the read-only
	// check cannot rely on a write scope.
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}
	// Plugin distribution reserves plugins- names and LiteLLM instance minting
	// reserves litellm- names; both prefixes act as provenance discriminators
	// during ingestion, so reserving the namespaces prevents user-created keys
	// from becoming ambiguous with server-minted key purposes.
	for _, reserved := range []string{auth.PluginAPIKeyNamePrefix, auth.LiteLLMAPIKeyNamePrefix} {
		if strings.HasPrefix(strings.TrimSpace(payload.Name), reserved) {
			return nil, oops.E(oops.CodeBadRequest, nil, "api key names starting with %q are reserved", reserved).LogError(ctx, s.logger)
		}
	}
	if payload.AgentID != nil || payload.DelegatedGrantsVersion != nil || payload.RequestedGrants != nil || payload.ExpiresAt != nil {
		if len(payload.PolicyGrants) > 0 {
			return nil, oops.E(oops.CodeBadRequest, nil, "policy_grants apply to ordinary keys; agent keys use requested_grants")
		}
		return s.createAgentKey(ctx, payload)
	}
	if len(payload.AuthClientChoices) > 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "auth_client_choices apply to agent keys")
	}
	scopes := map[string]struct{}{}
	for _, rawscope := range payload.Scopes {
		scope, ok := auth.APIKeyScopes[rawscope]
		if !ok || scope == auth.APIKeyScopeInvalid {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid api key scope: %s", scope).LogError(ctx, s.logger)
		}

		scopes[scope.String()] = struct{}{}
	}

	if len(scopes) == 0 {
		scopes = map[string]struct{}{
			auth.APIKeyScopeConsumer.String(): {},
		}
	}

	finalScopes := slices.Sorted(maps.Keys(scopes))

	// A hooks key only attributes a developer's own coding-agent telemetry and
	// carries no write powers, so any authenticated member of the org can mint
	// one as part of the self-serve browser sign-in the hook plugins run — no
	// role grant required. Directory-synced (SCIM) members frequently hold no
	// scope grant at all, not even org:read, so gating this on any scope locks
	// them out of hooks entirely. Every other scope (and any mix) stays
	// admin-only.
	if !slices.Equal(finalScopes, []string{auth.APIKeyScopeHooks.String()}) || len(payload.PolicyGrants) > 0 {
		if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
			return nil, err
		}
	}

	// A policy only covers MCP access, which needs a transport scope that reaches it.
	if len(payload.PolicyGrants) > 0 && !slices.ContainsFunc(finalScopes, func(scope string) bool {
		return scope == auth.APIKeyScopeConsumer.String() || scope == auth.APIKeyScopeProducer.String() || scope == auth.APIKeyScopeChat.String()
	}) {
		return nil, oops.E(oops.CodeBadRequest, nil, "policy_grants need a consumer, producer or chat scope")
	}

	fullKey, keyHash, displayPrefix, err := auth.GenerateAPIKeyMaterial(s.keyPrefix)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error generating api key").LogError(ctx, s.logger)
	}

	// Binding is explicit: ambient request project context must not turn an
	// organization-wide key into a project-bound key.
	var projectID uuid.NullUUID
	if payload.ProjectID != nil {
		id, err := uuid.Parse(*payload.ProjectID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid project ID")
		}
		project, err := s.projectRepo.GetProjectByIDAndOrganizationID(ctx, project_repo.GetProjectByIDAndOrganizationIDParams{
			ID: id, OrganizationID: authCtx.ActiveOrganizationID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, nil, "project not found")
		}
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "load key project").LogError(ctx, s.logger)
		}
		if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(project.ID)).Read()); err != nil {
			return nil, err
		}
		projectID = uuid.NullUUID{UUID: project.ID, Valid: true}
	}

	policy, err := s.validatedKeyPolicy(ctx, s.db, authCtx.ActiveOrganizationID, payload.PolicyGrants, projectID)
	if err != nil {
		return nil, err
	}
	policyAudit, err := PolicyAuditPayload(policy)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error preparing api key audit").LogError(ctx, s.logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing api keys").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	kr := s.repo.WithTx(dbtx)

	createdKey, err := kr.CreateAPIKey(ctx, repo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		Name:            payload.Name,
		KeyHash:         keyHash,
		KeyPrefix:       displayPrefix,
		Scopes:          finalScopes,
		CreatedByUserID: authCtx.UserID,
		ProjectID:       projectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error creating api key").LogError(ctx, s.logger)
	}
	if err := authz.PatchPrincipalGrants(ctx, dbtx, authCtx.ActiveOrganizationID, urn.NewAPIKeyPrincipal(createdKey.ID), policy, nil); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error saving api key policy").LogError(ctx, s.logger)
	}

	if err := s.audit.LogKeyCreate(ctx, dbtx, audit.LogKeyCreateEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        projectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		KeyURN:           urn.NewAPIKey(createdKey.ID),
		KeyName:          payload.Name,
		Scopes:           finalScopes,
		AgentCredential:  nil,
		PolicyGrants:     policyAudit,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error adding api key creation audit log").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error saving api key creation").LogError(ctx, s.logger)
	}

	return &gen.Key{
		ID:                     createdKey.ID.String(),
		Name:                   createdKey.Name,
		OrganizationID:         createdKey.OrganizationID,
		ProjectID:              conv.FromNullableUUID(createdKey.ProjectID),
		Key:                    &fullKey,
		KeyPrefix:              createdKey.KeyPrefix,
		Scopes:                 createdKey.Scopes,
		CreatedByUserID:        createdKey.CreatedByUserID,
		SubjectUrn:             nil,
		DelegatedGrants:        nil,
		DelegatedGrantsVersion: nil,
		ExpiresAt:              nil,
		PolicyGrants:           policyModel(policy),
		CreatedAt:              createdKey.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:              createdKey.UpdatedAt.Time.Format(time.RFC3339),
		LastAccessedAt:         nil,
	}, nil
}

func (s *Service) ListKeys(ctx context.Context, payload *gen.ListKeysPayload) (*gen.ListKeysResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if payload.AgentID != nil {
		if payload.Cursor != nil || payload.Limit != nil || payload.Search != nil ||
			payload.ProjectID != nil || payload.OrganizationWide != nil || payload.Scope != nil || payload.LastUsed != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "cursor, limit, search and filters cannot be combined with agent_id")
		}
		return s.listAgentKeys(ctx, *payload.AgentID)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	// Without a cursor the walk starts above every real row, so the keyset
	// comparison stays in the query and the index serves every page.
	params := repo.ListAPIKeysByOrganizationPageParams{
		OrganizationID:   authCtx.ActiveOrganizationID,
		CursorCreatedAt:  pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Infinity, Valid: true},
		CursorID:         uuid.Max,
		NamePattern:      pgtype.Text{String: "", Valid: false},
		BoundProjectID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OrganizationWide: false,
		Scope:            pgtype.Text{String: "", Valid: false},
		NeverUsed:        false,
		LastUsedAfter:    pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		LastUsedBefore:   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		PageLimit:        pgtype.Int4{Int32: 0, Valid: false},
	}
	filters := keyListFilters{
		projectID:        conv.PtrValOr(payload.ProjectID, ""),
		organizationWide: conv.PtrValOr(payload.OrganizationWide, false),
		scope:            conv.PtrValOr(payload.Scope, ""),
		lastUsed:         conv.PtrValOr(payload.LastUsed, ""),
	}
	if filters.projectID != "" {
		if filters.organizationWide {
			return nil, oops.E(oops.CodeBadRequest, nil, "project_id cannot be combined with organization_wide")
		}
		projectID, err := uuid.Parse(filters.projectID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid project_id")
		}
		// The digest in the cursor is taken over the canonical form.
		filters.projectID = projectID.String()
		params.BoundProjectID = uuid.NullUUID{UUID: projectID, Valid: true}
	}
	params.OrganizationWide = filters.organizationWide
	if filters.scope != "" {
		if scope, ok := auth.APIKeyScopes[filters.scope]; !ok || scope == auth.APIKeyScopeInvalid {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid api key scope: %s", filters.scope)
		}
		params.Scope = pgtype.Text{String: filters.scope, Valid: true}
	}
	neverUsed, lastUsedAfter, lastUsedBefore, ok := lastUsedBounds(filters.lastUsed, time.Now())
	if !ok {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid last_used: %s", filters.lastUsed)
	}
	params.NeverUsed = neverUsed
	params.LastUsedAfter = lastUsedAfter
	params.LastUsedBefore = lastUsedBefore
	search := ""
	if payload.Search != nil {
		search = strings.TrimSpace(*payload.Search)
	}
	if search != "" {
		params.NamePattern = pgtype.Text{String: keyNameContainsPattern(search), Valid: true}
	}
	cursorScope := keyListCursorScope(authCtx.ActiveOrganizationID, search, filters)
	if payload.Cursor != nil {
		createdAt, id, err := decodeKeyListCursor(*payload.Cursor, cursorScope)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor")
		}
		params.CursorCreatedAt = pgtype.Timestamptz{Time: createdAt, InfinityModifier: pgtype.Finite, Valid: true}
		params.CursorID = id
	}
	// No limit keeps the original contract: every matching key, no cursor.
	pageSize := 0
	if payload.Limit != nil {
		pageSize = *payload.Limit
		if pageSize < 1 || pageSize > maxListKeysPageSize {
			return nil, oops.E(oops.CodeBadRequest, nil, "limit must be between 1 and %d", maxListKeysPageSize)
		}
		// One row past the page says whether another page exists.
		params.PageLimit = pgtype.Int4{Int32: conv.SafeInt32(pageSize + 1), Valid: true}
	}

	keys, err := s.repo.ListAPIKeysByOrganizationPage(ctx, params)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing api keys").LogError(ctx, s.logger)
	}

	var nextCursor *string
	if pageSize > 0 && len(keys) > pageSize {
		keys = keys[:pageSize]
		last := keys[pageSize-1]
		cursor := encodeKeyListCursor(last.CreatedAt.Time, last.ID, cursorScope)
		nextCursor = &cursor
	}

	keyIDs := make([]uuid.UUID, 0, len(keys))
	for _, key := range keys {
		keyIDs = append(keyIDs, key.ID)
	}
	policies, err := keyPolicies(ctx, s.db, authCtx.ActiveOrganizationID, keyIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing api key policies").LogError(ctx, s.logger)
	}

	var result []*gen.Key
	for _, key := range keys {
		var lastAccessedAt *string
		if key.LastAccessedAt.Valid {
			formatted := key.LastAccessedAt.Time.Truncate(time.Minute).Format(time.RFC3339)
			lastAccessedAt = &formatted
		}

		result = append(result, &gen.Key{
			ID:                     key.ID.String(),
			Name:                   key.Name,
			OrganizationID:         key.OrganizationID,
			ProjectID:              conv.FromNullableUUID(key.ProjectID),
			Key:                    nil,
			KeyPrefix:              key.KeyPrefix,
			Scopes:                 key.Scopes,
			CreatedByUserID:        key.CreatedByUserID,
			SubjectUrn:             nil,
			DelegatedGrants:        nil,
			DelegatedGrantsVersion: nil,
			ExpiresAt:              nil,
			PolicyGrants:           policies[urn.NewAPIKeyPrincipal(key.ID).String()],
			CreatedAt:              key.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:              key.UpdatedAt.Time.Format(time.RFC3339),
			LastAccessedAt:         lastAccessedAt,
		})
	}

	return &gen.ListKeysResult{Keys: result, NextCursor: nextCursor}, nil
}

func (s *Service) RevokeKey(ctx context.Context, payload *gen.RevokeKeyPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	keyID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid key ID format")
	}
	loaded, loadErr := s.repo.GetAPIKeyByID(ctx, repo.GetAPIKeyByIDParams{ID: keyID, OrganizationID: authCtx.ActiveOrganizationID})
	if loadErr != nil && !errors.Is(loadErr, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, loadErr, "load API key for revocation").LogError(ctx, s.logger)
	}
	if loadErr == nil && loaded.SubjectUrn.Valid {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "access agent API keys").LogError(ctx, s.logger)
		}
		defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
		if err := s.revokeLoadedAgentKey(ctx, tx, loaded); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return oops.E(oops.CodeUnexpected, err, "save agent API key revocation").LogError(ctx, s.logger)
		}
		return nil
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error accessing api keys").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	kr := s.repo.WithTx(dbtx)

	managed, err := kr.IsAPIKeyManagedByActiveLiteLLMInstance(ctx, repo.IsAPIKeyManagedByActiveLiteLLMInstanceParams{
		ID:             keyID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check API key ownership").LogError(ctx, s.logger)
	}
	if managed {
		return oops.E(oops.CodeConflict, nil, "API key is managed by an active LiteLLM instance; revoke the instance instead")
	}

	deleted, err := kr.DeleteAPIKey(ctx, repo.DeleteAPIKeyParams{
		ID:             keyID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "error revoking api key").LogError(ctx, s.logger)
	}

	// A revoked key's policy goes with it, recorded in the revocation entry.
	revokedPolicy, err := authz.LoadGrants(ctx, dbtx, authCtx.ActiveOrganizationID, []urn.Principal{urn.NewAPIKeyPrincipal(keyID)})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error loading api key policy").LogError(ctx, s.logger)
	}
	revokedPolicyAudit, err := PolicyAuditPayload(grantsToRoleGrants(revokedPolicy))
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error preparing api key audit").LogError(ctx, s.logger)
	}
	if _, err := accessrepo.New(dbtx).DeletePrincipalGrantsByPrincipal(ctx, accessrepo.DeletePrincipalGrantsByPrincipalParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrn:   urn.NewAPIKeyPrincipal(keyID),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error removing api key policy").LogError(ctx, s.logger)
	}

	if err := s.audit.LogKeyRevoke(ctx, dbtx, audit.LogKeyRevokeEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        deleted.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		KeyURN:           urn.NewAPIKey(keyID),
		KeyName:          deleted.Name,
		Scopes:           deleted.Scopes,
		AgentCredential:  nil,
		PolicyGrants:     revokedPolicyAudit,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error adding api key revocation audit log").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error saving api key revocation").LogError(ctx, s.logger)
	}

	return nil
}

func (s *Service) VerifyKey(
	ctx context.Context,
	payload *gen.VerifyKeyPayload,
) (*gen.ValidateKeyResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	orgID := authCtx.ActiveOrganizationID
	orgMeta, err := s.orgsRepo.GetOrganizationMetadata(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch organization: %w", err)
	}

	rawProjects, err := s.projectRepo.ListProjectsByOrganization(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch projects: %w", err)
	}
	// A project-bound credential sees its own project and no other.
	if boundProjectID, bound := contextvalues.CredentialProject(ctx); bound {
		rawProjects = slices.DeleteFunc(rawProjects, func(p project_repo.Project) bool {
			return p.ID != boundProjectID
		})
	}

	result := &gen.ValidateKeyResult{
		Organization: parseOrg(orgMeta),
		Projects:     parseProjects(rawProjects),
		Scopes:       authCtx.APIKeyScopes,
	}

	return result, nil
}

func parseOrg(orgMeta organizations_repo.OrganizationMetadatum) *gen.ValidateKeyOrganization {
	return &gen.ValidateKeyOrganization{
		ID:   orgMeta.ID,
		Name: orgMeta.Name,
		Slug: orgMeta.Slug,
	}
}

func parseProjects(rawProjects []project_repo.Project) []*gen.ValidateKeyProject {
	projects := make([]*gen.ValidateKeyProject, len(rawProjects))
	for idx, p := range rawProjects {
		projects[idx] = &gen.ValidateKeyProject{
			ID:   p.ID.String(),
			Name: p.Name,
			Slug: p.Slug,
		}
	}

	return projects
}
