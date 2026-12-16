package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/remote_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/issuerurl"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urls"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Issuer discovery callers, as discovery telemetry names them.
const (
	// issuerDraftDiscovery fetches metadata to prefill an issuer form at the
	// project, organization or platform tier.
	issuerDraftDiscovery wellknown.IssuerDiscoveryCaller = "remote_session_issuer_draft"

	// issuerCreateDiscovery captures metadata when an issuer is created.
	issuerCreateDiscovery wellknown.IssuerDiscoveryCaller = "remote_session_issuer_create"

	// issuerRefreshDiscovery re-reads a stored issuer's metadata.
	issuerRefreshDiscovery wellknown.IssuerDiscoveryCaller = "remote_session_issuer_refresh"

	// federatedSignInDiscovery loads the OpenID document for federated sign-in.
	federatedSignInDiscovery wellknown.IssuerDiscoveryCaller = "federated_sign_in"
)

// resolveIssuerTunnelBinding validates a non-empty issuer tunnel binding. The
// binding is platform-admin-only and both resources must belong to the same
// project. An absent or empty value resolves to no binding so create callers
// can use it directly; update callers enforce authorization before treating an
// empty value as the clear sentinel.
func resolveIssuerTunnelBinding(ctx context.Context, logger *slog.Logger, q *repo.Queries, authCtx *contextvalues.AuthContext, projectID uuid.NullUUID, raw *string) (uuid.NullUUID, error) {
	none := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	raw = normalizeOptionalTunnelBinding(raw)
	if raw == nil || *raw == "" {
		return none, nil
	}
	if !authCtx.IsAdmin {
		return none, oops.E(oops.CodeForbidden, nil, "binding an identity provider to an MCP tunnel requires a platform admin").LogError(ctx, logger)
	}
	if !projectID.Valid {
		return none, oops.E(oops.CodeBadRequest, nil, "an organization-level identity provider cannot be bound to a project tunnel").LogError(ctx, logger)
	}
	tunnelID, err := uuid.Parse(*raw)
	if err != nil {
		return none, oops.E(oops.CodeBadRequest, err, "invalid tunneled_mcp_server_id").LogError(ctx, logger)
	}
	if _, err := q.GetTunneledMcpServerBinding(ctx, repo.GetTunneledMcpServerBindingParams{
		ID:             tunnelID,
		ProjectID:      projectID.UUID,
		OrganizationID: authCtx.ActiveOrganizationID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return none, oops.E(oops.CodeNotFound, err, "tunneled MCP server not found in this project").LogError(ctx, logger)
		}
		return none, oops.E(oops.CodeUnexpected, err, "get tunneled mcp server").LogError(ctx, logger)
	}
	return uuid.NullUUID{UUID: tunnelID, Valid: true}, nil
}

func normalizeOptionalTunnelBinding(raw *string) *string {
	if raw == nil {
		return nil
	}
	normalized := strings.TrimSpace(*raw)
	return &normalized
}

// FetchRemoteSessionIssuerMetadata fetches the outbound issuer's RFC 8414
// metadata document and returns a draft suitable for createRemoteSessionIssuer.
// Keyed by issuer URL, so no record need exist; nothing is persisted and the
// caller decides whether the draft is worth storing. RefreshRemoteSessionIssuerMetadata
// is the persisting counterpart for an issuer that already exists.
func (s *Service) FetchRemoteSessionIssuerMetadata(ctx context.Context, payload *gen.FetchRemoteSessionIssuerMetadataPayload) (*types.RemoteSessionIssuerDraft, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	// No project:read/write check: this handler never reads or writes any
	// project-owned data, it only fetches and reflects back the caller-supplied
	// issuer's own public RFC 8414 discovery document (nothing persisted, see
	// the doc comment above). There is no project resource here to gate.
	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	// Only surrounding operator-entered whitespace is a supported input convenience.
	// Paths, escaping, case, ports, and trailing slashes are issuer identity.
	issuerURL := strings.TrimSpace(payload.Issuer)
	if issuerURL == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "issuer is required").LogError(ctx, logger)
	}

	if !urls.IsAbsoluteHTTP(issuerURL) {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid issuer url").LogError(ctx, logger)
	}

	discovered, err := wellknown.IssuerDiscoverer{
		Caller: issuerDraftDiscovery,
		Mode:   wellknown.MergedIssuerDiscoveryMode,
		Client: nil,
		Policy: s.policy,
		Logger: logger,
	}.Discover(ctx, issuerURL)
	if err != nil {
		return nil, mapDiscoveryError(ctx, logger, err, oops.CodeBadRequest)
	}

	return buildIssuerDraft(discovered.Document, issuerURL, discovered.Warnings), nil
}

// RefreshRemoteSessionIssuerMetadata re-reads a project-owned issuer's RFC 8414
// metadata document and persists the discovered values, returning the updated
// issuer alongside any warnings.
//
// Organization-level issuers are inherited into projects for reading but are
// not writable here; they refresh through
// organizationRemoteSessionIssuers.refreshMetadata, matching how
// UpdateRemoteSessionIssuer scopes its write.
func (s *Service) RefreshRemoteSessionIssuerMetadata(ctx context.Context, payload *gen.RefreshRemoteSessionIssuerMetadataPayload) (*types.RemoteSessionIssuerRefresh, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	issuerID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	// project:write, not project:read: this persists.
	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "remote sign-in issuer changes"); err != nil {
		return nil, err
	}

	// Loaded before the transaction opens, because discovery below is an
	// upstream HTTP call under a ten-second budget and must not run while
	// holding a pooled connection. The update re-asserts this row's identity,
	// so a concurrent move or issuer rename aborts the write rather than
	// letting the gap be exploited.
	existing, err := repo.New(s.db).GetRemoteSessionIssuerByIDProjectOwned(ctx, repo.GetRemoteSessionIssuerByIDProjectOwnedParams{
		ID:        issuerID,
		ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get Authorization Server").LogError(ctx, logger)
	}

	params, warnings, err := refreshIssuerMetadata(ctx, logger, s.policy, s.jwksResolver, s.tunnels, existing)
	if err != nil {
		return nil, s.recordIssuerDiscoveryFailure(ctx, logger, existing, err)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock Authorization Server configuration").LogError(ctx, logger)
	}

	// Re-read under a row lock rather than reusing the pre-discovery read: an
	// updateIssuer that committed while discovery ran would otherwise land in
	// this entry's before/after diff and be attributed to the refresh. The lock
	// is taken after discovery finished, so it is never held across the upstream
	// call.
	locked, err := txRepo.GetRemoteSessionIssuerByIDForUpdate(ctx, repo.GetRemoteSessionIssuerByIDForUpdateParams{
		ID:        issuerID,
		ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeConflict, err, "%s", refreshConflictMessage).LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock Authorization Server").LogError(ctx, logger)
	}
	if !sameMetadataRefreshSnapshot(locked, existing) {
		return nil, oops.E(oops.CodeConflict, nil, "%s", refreshConflictMessage).LogError(ctx, logger)
	}

	beforeView := mv.BuildRemoteSessionIssuerView(locked)

	if err := guardEMAEndpointRefresh(ctx, txRepo, locked, params); err != nil {
		return nil, err
	}

	updated, err := txRepo.UpdateRemoteSessionIssuerDiscoveredMetadata(ctx, params)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeConflict, err, "%s", refreshConflictMessage).LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update Authorization Server discovered metadata").LogError(ctx, logger)
	}

	afterView := mv.BuildRemoteSessionIssuerView(updated)

	if err := s.auditLogger.LogRemoteSessionIssuerUpdate(ctx, dbtx, audit.LogRemoteSessionIssuerUpdateEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionIssuerURN: urn.NewRemoteSessionIssuer(updated.ID),
		Slug:                   updated.Slug,
		IssuerURL:              updated.Issuer,
		Name:                   conv.FromPGText[string](updated.Name),
		SnapshotBefore:         beforeView,
		SnapshotAfter:          afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log Authorization Server update").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return &types.RemoteSessionIssuerRefresh{Issuer: afterView, DiscoveryWarnings: warnings}, nil
}

// CreateRemoteSessionIssuer persists a new remote_session_issuer in the
// caller's project. The slug must be unique per project.
func (s *Service) CreateRemoteSessionIssuer(ctx context.Context, payload *gen.CreateRemoteSessionIssuerPayload) (*types.RemoteSessionIssuer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "remote sign-in issuer changes"); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	if strings.TrimSpace(payload.Slug) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "slug is required").LogError(ctx, logger)
	}
	if strings.TrimSpace(payload.Issuer) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "issuer is required").LogError(ctx, logger)
	}
	trimmedIssuer := strings.TrimSpace(payload.Issuer)
	if err := validateRemoteSessionProviderURLs(trimmedIssuer, remoteSessionProviderEndpoints{
		authorizationEndpoint: payload.AuthorizationEndpoint,
		tokenEndpoint:         payload.TokenEndpoint,
		revocationEndpoint:    payload.RevocationEndpoint,
		registrationEndpoint:  payload.RegistrationEndpoint,
		jwksURI:               payload.JwksURI,
		userinfoEndpoint:      payload.UserinfoEndpoint,
		introspectionEndpoint: payload.IntrospectionEndpoint,
	}); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid provider URL").LogError(ctx, logger)
	}

	// Operator-supplied and later rendered as a link, so it is validated here.
	// An empty value stays legal: the create query stores it as NULL.
	if v := conv.PtrValOr(payload.ClientSetupDocumentationURL, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_setup_documentation_url must be an absolute http(s) URL").LogError(ctx, logger)
	}

	logoAssetID, err := conv.PtrToNullUUID(payload.LogoAssetID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid logo asset id").LogError(ctx, logger)
	}

	tunnelID, err := resolveIssuerTunnelBinding(ctx, logger, repo.New(s.db), authCtx, uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}, payload.TunneledMcpServerID)
	if err != nil {
		return nil, err
	}

	// Discovery drops malformed documentation URLs, but a caller holding the write
	// scope can POST them without ever calling discover, and they are persisted
	// and later rendered as links. An empty value stays legal: the update queries
	// read it as the explicit "clear to NULL" sentinel.
	if v := conv.PtrValOr(payload.ServiceDocumentation, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "service_documentation must be an absolute http(s) URL").LogError(ctx, logger)
	}
	if v := conv.PtrValOr(payload.OpPolicyURI, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "op_policy_uri must be an absolute http(s) URL").LogError(ctx, logger)
	}
	if v := conv.PtrValOr(payload.OpTosURI, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "op_tos_uri must be an absolute http(s) URL").LogError(ctx, logger)
	}

	params := repo.CreateRemoteSessionIssuerParams{
		ProjectID:                           uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		OrganizationID:                      conv.ToPGText(authCtx.ActiveOrganizationID),
		Slug:                                payload.Slug,
		Issuer:                              trimmedIssuer,
		Name:                                conv.PtrToPGTextTrimmed(payload.Name),
		LogoAssetID:                         logoAssetID,
		ClientSetupDocumentationUrl:         conv.PtrToPGTextEmpty(payload.ClientSetupDocumentationURL),
		AuthorizationEndpoint:               conv.PtrToPGText(payload.AuthorizationEndpoint),
		TokenEndpoint:                       conv.PtrToPGText(payload.TokenEndpoint),
		RevocationEndpoint:                  conv.PtrToPGText(payload.RevocationEndpoint),
		RegistrationEndpoint:                conv.PtrToPGText(payload.RegistrationEndpoint),
		JwksUri:                             conv.PtrToPGText(payload.JwksURI),
		ServiceDocumentation:                conv.PtrToPGTextEmpty(payload.ServiceDocumentation),
		OpPolicyUri:                         conv.PtrToPGTextEmpty(payload.OpPolicyURI),
		OpTosUri:                            conv.PtrToPGTextEmpty(payload.OpTosURI),
		ScopesSupported:                     orEmptySlice(payload.ScopesSupported),
		GrantTypesSupported:                 orEmptySlice(payload.GrantTypesSupported),
		ResponseTypesSupported:              orEmptySlice(payload.ResponseTypesSupported),
		TokenEndpointAuthMethodsSupported:   orEmptySlice(payload.TokenEndpointAuthMethodsSupported),
		CodeChallengeMethodsSupported:       payload.CodeChallengeMethodsSupported,
		ClientIDMetadataDocumentSupported:   conv.PtrValOr(payload.ClientIDMetadataDocumentSupported, false),
		Oidc:                                conv.PtrValOr(payload.Oidc, false),
		Passthrough:                         conv.PtrValOr(payload.Passthrough, false),
		TunneledMcpServerID:                 tunnelID,
		AuthorizationGrantProfilesSupported: payload.AuthorizationGrantProfilesSupported,
		// Discovered fields forwarded from the draft. Omitted fields store NULL
		// ("not captured"), like code_challenge_methods_supported above.
		UserinfoEndpoint:                           conv.PtrToPGTextEmpty(payload.UserinfoEndpoint),
		IntrospectionEndpoint:                      conv.PtrToPGTextEmpty(payload.IntrospectionEndpoint),
		IntrospectionEndpointAuthMethodsSupported:  payload.IntrospectionEndpointAuthMethodsSupported,
		IDTokenSigningAlgValuesSupported:           payload.IDTokenSigningAlgValuesSupported,
		ClaimsSupported:                            payload.ClaimsSupported,
		BackchannelLogoutSupported:                 conv.PtrToPGBool(payload.BackchannelLogoutSupported),
		AuthorizationResponseIssParameterSupported: conv.PtrToPGBool(payload.AuthorizationResponseIssParameterSupported),
		ScopeOverride:                              scopeOverride(payload.ScopeOverride),
		OmitScopeFallback:                          conv.PtrToPGBool(payload.OmitScopeFallback),
		ResourceIndicatorSupported:                 conv.PtrToPGBool(payload.ResourceIndicatorSupported),
		Metadata:                                   nil,
		MetadataFetchedAt:                          pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		MetadataLastError:                          "",
		MetadataLastErrorUrl:                       "",
	}
	if err := s.preflightCreateDiscoverySlug(ctx, logger, &params); err != nil {
		return nil, err
	}
	s.recordCreateDiscovery(ctx, logger, tunnelID, &params, time.Now())

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	issuer, err := txRepo.CreateRemoteSessionIssuer(ctx, params)
	if err != nil {
		if isRemoteSessionIssuerSlugConflict(err) {
			return nil, oops.E(oops.CodeConflict, err, "an issuer with this slug already exists").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "create Authorization Server").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionIssuerCreate(ctx, dbtx, audit.LogRemoteSessionIssuerCreateEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionIssuerURN: urn.NewRemoteSessionIssuer(issuer.ID),
		Slug:                   issuer.Slug,
		IssuerURL:              issuer.Issuer,
		Name:                   conv.FromPGText[string](issuer.Name),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log Authorization Server creation").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return mv.BuildRemoteSessionIssuerView(issuer), nil
}

// resolveIssuerByPrecedence picks the single issuer a project should use out of
// every tier-visible candidate matching one upstream URL.
//
// Precedence is project > organization > platform, ranked by scopeOf so the
// ladder has one definition shared with issuer migration. Row order carries no
// tier information, so it can never stand in for this.
//
// Within a tier the oldest issuer wins. That tie-break is load-bearing rather
// than cosmetic: several project-tier rows on one URL are normal, because the
// manual attach form creates unconditionally and always has. Without it the
// endpoint would return whichever row the planner happened to emit first and
// two identical calls could disagree. Candidates arrive ordered oldest-first by
// created_at, so keeping the first of the best tier is "oldest" — see the query
// for why id ordering is not a substitute.
func resolveIssuerByPrecedence(candidates []repo.RemoteSessionIssuer) (repo.RemoteSessionIssuer, bool) {
	var best repo.RemoteSessionIssuer
	found := false

	for _, candidate := range candidates {
		if !found || scopeOf(candidate) < scopeOf(best) {
			best = candidate
			found = true
		}
	}

	return best, found
}

// UpdateRemoteSessionIssuer applies an optional patch to an existing
// remote_session_issuer.
func (s *Service) UpdateRemoteSessionIssuer(ctx context.Context, payload *gen.UpdateRemoteSessionIssuerPayload) (*types.RemoteSessionIssuer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	issuerID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	// slug and issuer are NOT NULL on the row. The SQL update treats an
	// explicit empty string as "clear to NULL" for the nullable endpoint and
	// documentation columns, but applying that to slug/issuer would violate the
	// constraint, so reject empty here with an actionable error before the
	// query runs.
	if payload.Slug != nil && strings.TrimSpace(*payload.Slug) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "slug cannot be set to empty").LogError(ctx, logger)
	}
	if payload.Issuer != nil && strings.TrimSpace(*payload.Issuer) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "issuer cannot be set to empty").LogError(ctx, logger)
	}
	tunneledMcpServerID := normalizeOptionalTunnelBinding(payload.TunneledMcpServerID)
	if tunneledMcpServerID != nil && !authCtx.IsAdmin {
		return nil, oops.E(oops.CodeForbidden, nil, "changing an identity provider's MCP tunnel binding requires a platform admin").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "remote sign-in issuer changes"); err != nil {
		return nil, err
	}
	if v := conv.PtrValOr(tunneledMcpServerID, ""); v != "" {
		if _, err := resolveIssuerTunnelBinding(ctx, logger, repo.New(s.db), authCtx, uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}, tunneledMcpServerID); err != nil {
			return nil, err
		}
	}

	// Operator-supplied and later rendered as a link, so it is validated here.
	// An empty value stays legal: the update query reads it as the explicit
	// "clear to NULL" sentinel.
	if v := conv.PtrValOr(payload.ClientSetupDocumentationURL, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_setup_documentation_url must be an absolute http(s) URL").LogError(ctx, logger)
	}

	// An empty logo asset id stays legal: the update query reads it as the
	// explicit "clear to NULL" sentinel. Any other value must be a uuid —
	// the query casts the text parameter, so a malformed value has to be
	// rejected here rather than surfacing as a Postgres cast error.
	if v := conv.PtrValOr(payload.LogoAssetID, ""); v != "" {
		if _, err := uuid.Parse(v); err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid logo asset id").LogError(ctx, logger)
		}
	}

	// Discovery drops malformed documentation URLs, but a caller holding the write
	// scope can POST them without ever calling discover, and they are persisted
	// and later rendered as links. An empty value stays legal: the update queries
	// read it as the explicit "clear to NULL" sentinel.
	if v := conv.PtrValOr(payload.ServiceDocumentation, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "service_documentation must be an absolute http(s) URL").LogError(ctx, logger)
	}
	if v := conv.PtrValOr(payload.OpPolicyURI, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "op_policy_uri must be an absolute http(s) URL").LogError(ctx, logger)
	}
	if v := conv.PtrValOr(payload.OpTosURI, ""); v != "" && !urls.IsAbsoluteHTTP(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "op_tos_uri must be an absolute http(s) URL").LogError(ctx, logger)
	}

	if err := validateRemoteSessionProviderURLChanges(payload.Issuer, remoteSessionProviderEndpoints{
		authorizationEndpoint: payload.AuthorizationEndpoint,
		tokenEndpoint:         payload.TokenEndpoint,
		revocationEndpoint:    payload.RevocationEndpoint,
		registrationEndpoint:  payload.RegistrationEndpoint,
		jwksURI:               payload.JwksURI,
		userinfoEndpoint:      payload.UserinfoEndpoint,
		introspectionEndpoint: payload.IntrospectionEndpoint,
	}); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid provider URL").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock Authorization Server configuration").LogError(ctx, logger)
	}

	// Keep the pre-update lookup strictly project-scoped: organization-level
	// issuers are edited via the organizationRemoteSessionIssuers service,
	// platform issuers only by platform admins, and the project-scoped
	// UpdateRemoteSessionIssuer below cannot modify either. Both inherited arms
	// stay off (IncludeOrganizational and IncludeGlobal false).
	existing, err := txRepo.GetRemoteSessionIssuerByIDForUpdate(ctx, repo.GetRemoteSessionIssuerByIDForUpdateParams{
		ID:        issuerID,
		ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get Authorization Server").LogError(ctx, logger)
	}

	beforeView := mv.BuildRemoteSessionIssuerView(existing)

	updated, err := txRepo.UpdateRemoteSessionIssuer(ctx, repo.UpdateRemoteSessionIssuerParams{
		Slug:                                conv.PtrToPGText(payload.Slug),
		Issuer:                              conv.PtrToPGTextTrimmed(payload.Issuer),
		Name:                                conv.PtrToPGText(payload.Name),
		LogoAssetID:                         conv.PtrToPGText(payload.LogoAssetID),
		ClientSetupDocumentationUrl:         conv.PtrToPGText(payload.ClientSetupDocumentationURL),
		AuthorizationEndpoint:               conv.PtrToPGText(payload.AuthorizationEndpoint),
		TokenEndpoint:                       conv.PtrToPGText(payload.TokenEndpoint),
		RevocationEndpoint:                  conv.PtrToPGText(payload.RevocationEndpoint),
		RegistrationEndpoint:                conv.PtrToPGText(payload.RegistrationEndpoint),
		JwksUri:                             conv.PtrToPGText(payload.JwksURI),
		ServiceDocumentation:                conv.PtrToPGText(payload.ServiceDocumentation),
		OpPolicyUri:                         conv.PtrToPGText(payload.OpPolicyURI),
		OpTosUri:                            conv.PtrToPGText(payload.OpTosURI),
		ScopesSupported:                     payload.ScopesSupported,
		GrantTypesSupported:                 payload.GrantTypesSupported,
		ResponseTypesSupported:              payload.ResponseTypesSupported,
		TokenEndpointAuthMethodsSupported:   payload.TokenEndpointAuthMethodsSupported,
		CodeChallengeMethodsSupported:       payload.CodeChallengeMethodsSupported,
		ClientIDMetadataDocumentSupported:   conv.PtrToPGBool(payload.ClientIDMetadataDocumentSupported),
		TunneledMcpServerID:                 conv.PtrToPGText(tunneledMcpServerID),
		UserinfoEndpoint:                    conv.PtrToPGText(payload.UserinfoEndpoint),
		IntrospectionEndpoint:               conv.PtrToPGText(payload.IntrospectionEndpoint),
		AuthorizationGrantProfilesSupported: payload.AuthorizationGrantProfilesSupported,
		IntrospectionEndpointAuthMethodsSupported:  payload.IntrospectionEndpointAuthMethodsSupported,
		IDTokenSigningAlgValuesSupported:           payload.IDTokenSigningAlgValuesSupported,
		ClaimsSupported:                            payload.ClaimsSupported,
		BackchannelLogoutSupported:                 conv.PtrToPGBool(payload.BackchannelLogoutSupported),
		AuthorizationResponseIssParameterSupported: conv.PtrToPGBool(payload.AuthorizationResponseIssParameterSupported),
		ScopeOverride:                              payload.ScopeOverride,
		OmitScopeFallback:                          conv.PtrToPGBool(payload.OmitScopeFallback),
		ResourceIndicatorSupported:                 conv.PtrToPGBool(payload.ResourceIndicatorSupported),
		Oidc:                                       conv.PtrToPGBool(payload.Oidc),
		Passthrough:                                conv.PtrToPGBool(payload.Passthrough),
		ID:                                         issuerID,
		ProjectID:                                  uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update Authorization Server").LogError(ctx, logger)
	}

	if issuerBindingConfigurationChanged(existing, updated) {
		if err := guardEMABindingsForIssuer(ctx, txRepo, authCtx.ActiveOrganizationID, *authCtx.ProjectID, issuerID); err != nil {
			return nil, err
		}
	}

	if err := requireIssuerTokenEndpointForSelfClients(ctx, logger, txRepo, updated); err != nil {
		return nil, err
	}

	afterView := mv.BuildRemoteSessionIssuerView(updated)

	if err := s.auditLogger.LogRemoteSessionIssuerUpdate(ctx, dbtx, audit.LogRemoteSessionIssuerUpdateEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionIssuerURN: urn.NewRemoteSessionIssuer(updated.ID),
		Slug:                   updated.Slug,
		IssuerURL:              updated.Issuer,
		Name:                   conv.FromPGText[string](updated.Name),
		SnapshotBefore:         beforeView,
		SnapshotAfter:          afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log Authorization Server update").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return afterView, nil
}

func (s *Service) ListRemoteSessionIssuers(ctx context.Context, payload *gen.ListRemoteSessionIssuersPayload) (*gen.ListRemoteSessionIssuersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, s.logger)
	}
	hosts, err := upstreamHostCandidates(conv.PtrValOr(payload.UpstreamHost, ""))
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid upstream_host")
	}
	// Goa validates the enum; empty means every tier.
	tier := conv.PtrValOr(payload.Tier, "")

	rows, err := repo.New(s.db).ListRemoteSessionIssuersByProjectID(ctx, repo.ListRemoteSessionIssuersByProjectIDParams{
		ProjectID:             uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		OrganizationID:        conv.ToPGText(authCtx.ActiveOrganizationID),
		IncludeProject:        tier == "" || tier == "project",
		IncludeOrganizational: tier == "" || tier == "organization",
		IncludeGlobal:         tier == "" || tier == "platform",
		Search:                containsPattern(conv.PtrValOr(payload.Search, "")),
		Hosts:                 hosts,
		Cursor:                cursor,
		LimitValue:            limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list Authorization Servers").LogError(ctx, s.logger)
	}

	items := make([]*types.RemoteSessionIssuer, 0, len(rows))
	for _, row := range rows {
		items = append(items, mv.BuildRemoteSessionIssuerView(row))
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].ID.String()
		nextCursor = &c
	}

	return &gen.ListRemoteSessionIssuersResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// GetRemoteSessionIssuer resolves a single issuer by id, slug, or outbound
// issuer URL. Exactly one of the three must be supplied.
//
// The not-found returns are logged at warn rather than error on purpose. A miss
// is a client-fault 404, and .LogError would also mark the OpenTelemetry span as
// errored — which matters most for the issuer arm, where a miss is the normal
// path: automatic setup asks "does an identity provider already describe this
// upstream?" and creates one when the answer is no. See AGE-3082 for the
// codebase-wide migration of the remaining CodeNotFound .LogError call sites.
func (s *Service) GetRemoteSessionIssuer(ctx context.Context, payload *gen.GetRemoteSessionIssuerPayload) (*types.RemoteSessionIssuer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	hasID := payload.ID != nil && *payload.ID != ""
	hasSlug := payload.Slug != nil && *payload.Slug != ""
	hasIssuer := payload.Issuer != nil && strings.TrimSpace(*payload.Issuer) != ""
	if conv.Ternary(hasID, 1, 0)+conv.Ternary(hasSlug, 1, 0)+conv.Ternary(hasIssuer, 1, 0) != 1 {
		return nil, oops.E(oops.CodeBadRequest, nil, "exactly one of id, slug, or issuer is required").LogError(ctx, logger)
	}

	var issuer repo.RemoteSessionIssuer
	switch {
	case hasID:
		issuerID, err := uuid.Parse(*payload.ID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
		}
		if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
			return nil, err
		}
		issuer, err = repo.New(s.db).GetRemoteSessionIssuerByID(ctx, repo.GetRemoteSessionIssuerByIDParams{
			ID:                    issuerID,
			ProjectID:             uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
			OrganizationID:        conv.ToPGText(authCtx.ActiveOrganizationID),
			IncludeOrganizational: true,
			IncludeGlobal:         true,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogWarn(ctx, logger)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "get Authorization Server").LogError(ctx, logger)
		}
	case hasIssuer:
		if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
			return nil, err
		}

		canonical, err := issuerurl.Parse(*payload.Issuer)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogError(ctx, logger)
		}

		// Both inherited tiers are in scope: an organization-level or platform
		// issuer describing this upstream is one the project may attach its own
		// client to, so it counts as found.
		candidates, err := repo.New(s.db).ListRemoteSessionIssuersByIssuerURL(ctx, repo.ListRemoteSessionIssuersByIssuerURLParams{
			Issuers:               canonical.MatchCandidates(),
			ProjectID:             uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
			IncludeOrganizational: true,
			OrganizationID:        conv.ToPGText(authCtx.ActiveOrganizationID),
			IncludeGlobal:         true,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list Authorization Servers by issuer url").LogError(ctx, logger)
		}

		// Unlike id and slug, an issuer URL can match several rows: duplicates
		// across tiers are legitimate by design. Precedence decides which one the
		// project should use.
		match, found := resolveIssuerByPrecedence(candidates)
		if !found {
			return nil, oops.E(oops.CodeNotFound, nil, "Authorization Server not found").LogWarn(ctx, logger)
		}
		issuer = match
	default: // hasSlug
		if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
			return nil, err
		}
		var err error
		issuer, err = repo.New(s.db).GetRemoteSessionIssuerBySlug(ctx, repo.GetRemoteSessionIssuerBySlugParams{
			Slug:      *payload.Slug,
			ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogWarn(ctx, logger)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "get Authorization Server").LogError(ctx, logger)
		}
	}

	return mv.BuildRemoteSessionIssuerView(issuer), nil
}

// GetRemoteSessionIssuerDuplicatePreflight reports the issuers this project can
// already see that describe a given outbound authorization server, so a create
// or edit form can warn before adding a second record for one issuer.
//
// Both inherited tiers are in scope, matching GetRemoteSessionIssuer's issuer
// arm: an organization-level or platform record describing this URL is one the
// project may attach its own client to instead. The project arm stays
// project_id = this project, so a sibling project's records never surface.
func (s *Service) GetRemoteSessionIssuerDuplicatePreflight(ctx context.Context, payload *gen.GetRemoteSessionIssuerDuplicatePreflightPayload) (*types.RemoteSessionIssuerDuplicatePreflight, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	canonical, err := issuerurl.Parse(conv.PtrValOrEmpty(payload.Issuer, ""))
	if err != nil {
		return emptyIssuerDuplicatePreflight(), nil
	}

	// Reuses the resolver's own query rather than a preflight-specific one, so
	// the two can never disagree about which records describe a URL. It carries
	// no LIMIT, because precedence resolution needs the whole candidate set;
	// buildIssuerDuplicatePreflight truncates the response instead.
	candidates, err := repo.New(s.db).ListRemoteSessionIssuersByIssuerURL(ctx, repo.ListRemoteSessionIssuersByIssuerURLParams{
		Issuers:               canonical.MatchCandidates(),
		ProjectID:             uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		IncludeOrganizational: true,
		OrganizationID:        conv.ToPGText(authCtx.ActiveOrganizationID),
		IncludeGlobal:         true,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list Authorization Servers by issuer url").LogError(ctx, logger)
	}

	// projectName stays empty at this tier: every project-specific match belongs
	// to the caller's own project, which the caller is already looking at.
	rows := make([]issuerDuplicateCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		rows = append(rows, issuerDuplicateCandidateFromRecord(candidate))
	}

	return buildIssuerDuplicatePreflight(rows), nil
}

// DeleteRemoteSessionIssuer soft-deletes an issuer. Blocked when any
// non-deleted remote_session_clients still reference it.
func (s *Service) DeleteRemoteSessionIssuer(ctx context.Context, payload *gen.DeleteRemoteSessionIssuerPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	issuerID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Serialize the count-then-delete below against client creation: every
	// client writer takes this advisory lock before binding a client to the
	// issuer. Without it a create commits in the gap and strands a live client
	// on a deleted issuer, because the soft delete only rewrites deleted_at and
	// its FOR NO KEY UPDATE row lock does not conflict with the FOR KEY SHARE
	// the client insert's foreign key takes. Taking the advisory lock before any
	// row lock also matches the order the create paths use, so neither can
	// deadlock against the other.
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock Authorization Server for client binding").LogError(ctx, logger)
	}

	// Establish the issuer belongs to the caller's project before counting
	// clients, so a foreign or platform issuer id returns NotFound. Without this
	// pre-read the unscoped count below runs first: a platform issuer that some
	// tenant has attached to would return a 409 (a cross-tenant existence oracle),
	// and one with no clients would fall through to the project-scoped delete,
	// match nothing, and return a silent success. Both inherited arms stay off: a
	// tenant must never delete an organization-level or platform issuer here.
	if _, err := txRepo.GetRemoteSessionIssuerByID(ctx, repo.GetRemoteSessionIssuerByIDParams{
		ID:                    issuerID,
		ProjectID:             uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		OrganizationID:        conv.ToPGText(authCtx.ActiveOrganizationID),
		IncludeOrganizational: false,
		IncludeGlobal:         false,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "get Authorization Server").LogError(ctx, logger)
	}

	clientCount, err := txRepo.CountRemoteSessionClientsByIssuerID(ctx, issuerID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count Clients").LogError(ctx, logger)
	}
	if clientCount > 0 {
		return oops.E(oops.CodeConflict, nil, "Authorization Server has active clients; delete the clients first").LogError(ctx, logger)
	}
	trustedCount, err := txRepo.CountTrustedUserSessionIssuersByRemoteSessionIssuerID(ctx, issuerID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count MCP sign-ins that trust issuer").LogError(ctx, logger)
	}
	if trustedCount > 0 {
		return oops.E(oops.CodeConflict, nil, "Authorization Server is trusted by active MCP sign-ins; unlink them first").LogError(ctx, logger)
	}

	if err := guardEMABindingsForIssuer(ctx, txRepo, authCtx.ActiveOrganizationID, *authCtx.ProjectID, issuerID); err != nil {
		return err
	}

	deleted, err := txRepo.DeleteRemoteSessionIssuer(ctx, repo.DeleteRemoteSessionIssuerParams{
		ID:        issuerID,
		ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "delete Authorization Server").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionIssuerDelete(ctx, dbtx, audit.LogRemoteSessionIssuerDeleteEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionIssuerURN: urn.NewRemoteSessionIssuer(deleted.ID),
		Slug:                   deleted.Slug,
		IssuerURL:              deleted.Issuer,
		Name:                   conv.FromPGText[string](deleted.Name),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log Authorization Server deletion").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return nil
}

// IssuerURLsEqual compares issuer identifiers byte-for-byte, as discovery and
// token validation require. A trailing slash is significant, not URL decoration.
func IssuerURLsEqual(a, b string) bool {
	return a == b
}

// maxMessageValueBytes caps an upstream-controlled string quoted in a warning
// or error, so a hostile document cannot pad what is stored and shown.
const maxMessageValueBytes = 200

// truncateForMessage shortens s to maxMessageValueBytes on a rune boundary,
// marking the cut with an ellipsis.
func truncateForMessage(s string) string {
	if len(s) <= maxMessageValueBytes {
		return s
	}
	cut := maxMessageValueBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// pageLimit clamps the user-supplied limit into the documented range and
// returns it as an int32 ready for sqlc parameters. The clamp guarantees the
// value stays within int32 range.
func pageLimit(in *int) int32 {
	limit := constants.DefaultPageLimit
	if in != nil {
		limit = *in
	}
	if limit <= 0 {
		limit = constants.DefaultPageLimit
	}
	if limit > constants.MaxPageLimit {
		limit = constants.MaxPageLimit
	}
	return int32(limit)
}

// containsPattern turns free text into a LIKE pattern matching it anywhere,
// with LIKE's own wildcards escaped so "50%" or "my_idp" match literally. Blank
// text is NULL: no filter.
func containsPattern(text string) pgtype.Text {
	text = strings.TrimSpace(text)
	if text == "" {
		return pgtype.Text{String: "", Valid: false}
	}
	escaped := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(text)
	return pgtype.Text{String: "%" + escaped + "%", Valid: true}
}

// upstreamHostCandidates expands an upstream host into the issuer hosts that
// may sign users in to it: the host itself and each parent domain of at least
// two labels, so mcp.linear.app yields mcp.linear.app and linear.app but never
// the bare "app". A port other than 443 or 80 is kept on every candidate; those
// two are dropped, matching the listing query's normalization of stored issuer
// URLs. IP addresses have no parent domains. Blank input yields no candidates,
// which the query reads as no filter.
func upstreamHostCandidates(raw string) ([]string, error) {
	host := strings.ToLower(strings.TrimSpace(raw))
	if host == "" {
		return []string{}, nil
	}
	if strings.ContainsAny(host, "/?#@ ") {
		return nil, fmt.Errorf("upstream host %q must be a bare host, without scheme, path or credentials", raw)
	}

	port := ""
	if h, p, err := net.SplitHostPort(host); err == nil {
		host = h
		if p != "443" && p != "80" {
			port = ":" + p
		}
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return nil, fmt.Errorf("upstream host %q has no host name", raw)
	}

	if net.ParseIP(host) != nil {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		return []string{host + port}, nil
	}

	labels := strings.Split(host, ".")
	candidates := []string{host + port}
	for i := 1; i < len(labels)-1; i++ {
		candidates = append(candidates, strings.Join(labels[i:], ".")+port)
	}
	return candidates, nil
}

// parseCursor decodes a list cursor. Cursors are the id of the last row
// on the previous page; an empty/nil cursor means "start of list".
func parseCursor(cursor *string) (uuid.NullUUID, error) {
	if cursor == nil || *cursor == "" {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	id, err := uuid.Parse(*cursor)
	if err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, fmt.Errorf("parse cursor: %w", err)
	}
	return uuid.NullUUID{UUID: id, Valid: true}, nil
}

// issuerBindingConfigurationChanged compares the effective persisted values, so
// omitted fields, no-op patches, and presentation-only edits do not require an
// unlink. Callers keep the issuer advisory lock through update, guard and commit;
// a rejected configuration update is rolled back with the transaction.
func issuerBindingConfigurationChanged(before, after repo.RemoteSessionIssuer) bool {
	return before.Issuer != after.Issuer ||
		before.AuthorizationEndpoint.String != after.AuthorizationEndpoint.String ||
		before.TokenEndpoint.String != after.TokenEndpoint.String ||
		before.RevocationEndpoint.String != after.RevocationEndpoint.String ||
		before.RegistrationEndpoint.String != after.RegistrationEndpoint.String ||
		before.JwksUri.String != after.JwksUri.String ||
		before.UserinfoEndpoint.String != after.UserinfoEndpoint.String ||
		before.IntrospectionEndpoint.String != after.IntrospectionEndpoint.String ||
		before.TunneledMcpServerID != after.TunneledMcpServerID
}
