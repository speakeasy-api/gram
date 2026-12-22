package remotesessions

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

	adminrsgen "github.com/speakeasy-api/gram/server/gen/admin_remote_sessions"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/issuerurl"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urls"
)

// The adminRemoteSessions handlers curate global remote_session_issuer /
// remote_session_client records (project_id NULL AND organization_id NULL),
// shared across every organization. No project/org exists to scope an RBAC
// grant, so each handler gates inline on the platform-admin flag; audit is
// structured-logs only (audit_log.organization_id is NOT NULL).

// orEmptySlice coalesces a nil slice to empty. Most remote_session_issuers
// *_supported columns are NOT NULL: on INSERT an explicit NULL bypasses their
// empty-array default, and on UPDATE it violates the constraint outright. The
// nullable code_challenge_methods_supported needs it for a different reason:
// on paths where discovery ran, a document omitting the field must persist as
// the empty array ("captured; the upstream advertises nothing"), keeping NULL
// reserved for rows discovery has never captured. The arrays are all OPTIONAL
// in RFC 8414, so an upstream that omits one decodes to a nil slice and
// reaches the write path routinely.
func orEmptySlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// scopeOverride stores omitted and empty alike as NULL; an empty override is never meant.
func scopeOverride(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// logGlobalMutation records a structured-log audit line (actor, action,
// subject) for a global mutation, standing in for the auditlogs rows globals
// can't have. Call it only after the transaction commits so the log never
// claims a mutation that rolled back.
func logGlobalMutation(ctx context.Context, logger *slog.Logger, authCtx globalActor, action, subject, subjectID string) {
	logger.InfoContext(ctx, "global outbound session "+subject+" "+action,
		attr.SlogAuditAction(action),
		attr.SlogAuditSubject(subject),
		attr.SlogAuditSubjectID(subjectID),
		attr.SlogAuthUserEmail(authCtx.email),
	)
}

// --- Global issuers ---

// CreateGlobalIssuer creates a global remote_session_issuer (project_id NULL,
// organization_id NULL), reusing CreateRemoteSessionIssuer with NULL scoping.
func (s *Service) CreateGlobalIssuer(ctx context.Context, payload *adminrsgen.CreateGlobalIssuerPayload) (*types.RemoteSessionIssuer, error) {
	return s.createGlobalIssuer(ctx, payload, nil)
}

func (s *Service) createGlobalIssuer(ctx context.Context, payload *adminrsgen.CreateGlobalIssuerPayload, callerTx pgx.Tx) (*types.RemoteSessionIssuer, error) {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(payload.Slug) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "slug is required").LogError(ctx, logger)
	}
	if strings.TrimSpace(payload.Issuer) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "issuer is required").LogError(ctx, logger)
	}
	if conv.PtrValOr(payload.TunneledMcpServerID, "") != "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "a global Authorization Server cannot be bound to a project tunnel").LogError(ctx, logger)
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
		ProjectID:                           uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OrganizationID:                      pgtype.Text{String: "", Valid: false},
		Slug:                                strings.TrimSpace(payload.Slug),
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
		AuthorizationGrantProfilesSupported: payload.AuthorizationGrantProfilesSupported,
		ResponseTypesSupported:              orEmptySlice(payload.ResponseTypesSupported),
		TokenEndpointAuthMethodsSupported:   orEmptySlice(payload.TokenEndpointAuthMethodsSupported),
		// Unlike the NOT NULL siblings above, deliberately not orEmptySlice:
		// the column is nullable, and an omitted payload field must store NULL
		// ("not captured") rather than the empty array ("the issuer advertises
		// no methods").
		CodeChallengeMethodsSupported:     payload.CodeChallengeMethodsSupported,
		ClientIDMetadataDocumentSupported: conv.PtrValOr(payload.ClientIDMetadataDocumentSupported, false),
		Oidc:                              conv.PtrValOr(payload.Oidc, false),
		Passthrough:                       conv.PtrValOr(payload.Passthrough, false),
		TunneledMcpServerID:               uuid.NullUUID{UUID: uuid.Nil, Valid: false},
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
	s.recordCreateDiscovery(ctx, logger, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, &params, time.Now(), nil)

	dbtx := callerTx
	if dbtx == nil {
		ownTx, err := s.db.Begin(ctx)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
		}
		defer o11y.NoLogDefer(func() error { return ownTx.Rollback(ctx) })
		dbtx = ownTx
	}

	issuer, err := repo.New(dbtx).CreateRemoteSessionIssuer(ctx, params)
	if err != nil {
		if isGlobalRemoteSessionIssuerSlugConflict(err) {
			return nil, oops.E(oops.CodeConflict, err, "a global issuer with this slug already exists").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "create global Authorization Server").LogError(ctx, logger)
	}

	if callerTx != nil {
		return mv.BuildRemoteSessionIssuerView(issuer), nil
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	logGlobalMutation(ctx, logger, authCtx, "create", "issuer", issuer.ID.String())

	return mv.BuildRemoteSessionIssuerView(issuer), nil
}

// GetGlobalIssuerDuplicatePreflight reports the global issuers that already
// describe a given outbound authorization server, so the catalog create and edit
// forms can warn before curating a second entry for one issuer.
//
// Scoped to the global partition. Tenant issuers naming the same URL are not
// reported: ListGlobalIssuerConvergenceCandidates is the surface for those, and
// answering that question here would put another organization's configuration
// in front of a form that is only asking about the shared catalog.
func (s *Service) GetGlobalIssuerDuplicatePreflight(ctx context.Context, payload *adminrsgen.GetGlobalIssuerDuplicatePreflightPayload) (*types.RemoteSessionIssuerDuplicatePreflight, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	canonical, err := issuerurl.Parse(conv.PtrValOrEmpty(payload.Issuer, ""))
	if err != nil {
		return emptyIssuerDuplicatePreflight(), nil
	}

	candidates, err := repo.New(s.db).ListGlobalRemoteSessionIssuersByIssuerURL(ctx, repo.ListGlobalRemoteSessionIssuersByIssuerURLParams{
		Issuers:    canonical.MatchCandidates(),
		LimitValue: maxIssuerDuplicateMatchesPerTier,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list global Authorization Servers by issuer url").LogError(ctx, logger)
	}

	rows := make([]issuerDuplicateCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		rows = append(rows, issuerDuplicateCandidateFromRecord(candidate))
	}

	return buildIssuerDuplicatePreflight(rows), nil
}

// ListGlobalIssuers lists the global remote_session_issuers, each with the
// global and tenant-owned client counts that decide whether it can be deleted.
func (s *Service) ListGlobalIssuers(ctx context.Context, payload *adminrsgen.ListGlobalIssuersPayload) (*adminrsgen.ListGlobalRemoteSessionIssuersResult, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, logger)
	}

	rows, err := repo.New(s.db).ListGlobalRemoteSessionIssuers(ctx, repo.ListGlobalRemoteSessionIssuersParams{
		Cursor:     cursor,
		LimitValue: limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list global Authorization Servers").LogError(ctx, logger)
	}

	items := make([]*adminrsgen.GlobalRemoteSessionIssuer, 0, len(rows))
	for _, row := range rows {
		items = append(items, &adminrsgen.GlobalRemoteSessionIssuer{
			EmaBindingCount:               nil, // Counts are available on the detail response only.
			Issuer:                        mv.BuildRemoteSessionIssuerView(row.RemoteSessionIssuer),
			GlobalClientCount:             int(row.GlobalClientCount),
			TenantClientCount:             int(row.TenantClientCount),
			TrustedUserSessionIssuerCount: int(row.TrustedUserSessionIssuerCount),
		})
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].RemoteSessionIssuer.ID.String()
		nextCursor = &c
	}

	return &adminrsgen.ListGlobalRemoteSessionIssuersResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// GetGlobalIssuer resolves a global remote_session_issuer by id, with the same
// client counts the listing carries and the active identity-chaining binding
// count, so the detail view can describe a delete without a second round trip.
func (s *Service) GetGlobalIssuer(ctx context.Context, payload *adminrsgen.GetGlobalIssuerPayload) (*adminrsgen.GlobalRemoteSessionIssuer, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	issuerID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	row, err := repo.New(s.db).GetGlobalRemoteSessionIssuerWithClientCountsByID(ctx, issuerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get global Authorization Server").LogError(ctx, logger)
	}

	emaCount, err := repo.New(s.db).CountActiveEMABindingsForIssuer(ctx, repo.CountActiveEMABindingsForIssuerParams{IssuerID: issuerID, OrganizationID: "", ProjectID: uuid.Nil})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count global issuer identity-chaining bindings").LogError(ctx, logger)
	}

	return &adminrsgen.GlobalRemoteSessionIssuer{
		EmaBindingCount:               new(int(emaCount)),
		Issuer:                        mv.BuildRemoteSessionIssuerView(row.RemoteSessionIssuer),
		GlobalClientCount:             int(row.GlobalClientCount),
		TenantClientCount:             int(row.TenantClientCount),
		TrustedUserSessionIssuerCount: int(row.TrustedUserSessionIssuerCount),
	}, nil
}

// UpdateGlobalIssuer patches a global remote_session_issuer.
func (s *Service) UpdateGlobalIssuer(ctx context.Context, payload *adminrsgen.UpdateGlobalIssuerPayload) (*types.RemoteSessionIssuer, error) {
	return s.updateGlobalIssuer(ctx, payload, nil)
}

func (s *Service) updateGlobalIssuer(ctx context.Context, payload *adminrsgen.UpdateGlobalIssuerPayload, callerTx pgx.Tx) (*types.RemoteSessionIssuer, error) {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	issuerID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	if payload.Slug != nil && strings.TrimSpace(*payload.Slug) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "slug cannot be set to empty").LogError(ctx, logger)
	}
	if payload.Issuer != nil && strings.TrimSpace(*payload.Issuer) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "issuer cannot be set to empty").LogError(ctx, logger)
	}
	if conv.PtrValOr(payload.TunneledMcpServerID, "") != "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "a global Authorization Server cannot be bound to a project tunnel").LogError(ctx, logger)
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

	// Revocation endpoint must be HTTPS, or HTTP on loopback where a token
	// never crosses a network: tokens are sensitive credentials that must not
	// be transmitted in plaintext. An empty value stays legal.
	if v := conv.PtrValOr(payload.RevocationEndpoint, ""); v != "" && !urls.IsAbsoluteHTTPSOrLoopback(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "revocation_endpoint must be an absolute https URL, or http on loopback").LogError(ctx, logger)
	}
	if v := conv.PtrValOr(payload.UserinfoEndpoint, ""); v != "" && !urls.IsAbsoluteHTTPSOrLoopback(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "userinfo_endpoint must be an absolute https URL, or http on loopback").LogError(ctx, logger)
	}
	if v := conv.PtrValOr(payload.IntrospectionEndpoint, ""); v != "" && !urls.IsAbsoluteHTTPSOrLoopback(v) {
		return nil, oops.E(oops.CodeBadRequest, nil, "introspection_endpoint must be an absolute https URL, or http on loopback").LogError(ctx, logger)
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

	dbtx := callerTx
	if dbtx == nil {
		ownTx, err := s.db.Begin(ctx)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
		}
		defer o11y.NoLogDefer(func() error { return ownTx.Rollback(ctx) })
		dbtx = ownTx
	}

	txRepo := repo.New(dbtx)
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock global Authorization Server configuration").LogError(ctx, logger)
	}

	// Resolve and lock only the global partition before inspecting EMA bindings.
	existing, err := txRepo.GetGlobalRemoteSessionIssuerByIDForUpdate(ctx, issuerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock global Authorization Server").LogError(ctx, logger)
	}

	updated, err := txRepo.UpdateGlobalRemoteSessionIssuer(ctx, repo.UpdateGlobalRemoteSessionIssuerParams{
		// Trimmed so the stored slug/issuer match what the emptiness validation
		// above saw; whitespace-only never reaches here, so the trimmed-empty →
		// NULL (keep) behavior of PtrToPGTextTrimmed cannot trigger.
		Slug:                                conv.PtrToPGTextTrimmed(payload.Slug),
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
		AuthorizationGrantProfilesSupported: payload.AuthorizationGrantProfilesSupported,
		ResponseTypesSupported:              payload.ResponseTypesSupported,
		TokenEndpointAuthMethodsSupported:   payload.TokenEndpointAuthMethodsSupported,
		CodeChallengeMethodsSupported:       payload.CodeChallengeMethodsSupported,
		ClientIDMetadataDocumentSupported:   conv.PtrToPGBool(payload.ClientIDMetadataDocumentSupported),
		UserinfoEndpoint:                    conv.PtrToPGText(payload.UserinfoEndpoint),
		IntrospectionEndpoint:               conv.PtrToPGText(payload.IntrospectionEndpoint),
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
	})
	if err != nil {
		if isGlobalRemoteSessionIssuerSlugConflict(err) {
			return nil, oops.E(oops.CodeConflict, err, "a global issuer with this slug already exists").LogError(ctx, logger)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update global Authorization Server").LogError(ctx, logger)
	}
	if issuerBindingConfigurationChanged(existing, updated) {
		if err := guardEMABindingsForIssuer(ctx, repo.New(dbtx), "", uuid.Nil, issuerID); err != nil {
			return nil, err
		}
	}

	if err := requireIssuerTokenEndpointForSelfClients(ctx, logger, txRepo, updated); err != nil {
		return nil, err
	}

	// Interim decision: editing the issuer URL clears its stored metadata, so
	// the edit is refused while a trusted federated client uses the issuer,
	// instead of rediscovering here. Revisit when issuer editing or federated
	// sign-in changes.
	if err := validateTrustedIdentityProviderIssuerClients(ctx, txRepo, s.policy, existing, updated); err != nil {
		if errors.Is(err, ErrFederatedHostLookupUnavailable) {
			return nil, oops.E(oops.CodeUnavailable, err, "could not resolve the trusted identity provider's hosts; try again").LogError(ctx, logger)
		}
		if errors.Is(err, errTrustedIdentityProviderClientIneligible) {
			return nil, oops.E(oops.CodeBadRequest, err, "update would make a client ineligible for identity-provider login: %v", err).LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "validate clients that trust global Authorization Server").LogError(ctx, logger)
	}

	if callerTx != nil {
		return mv.BuildRemoteSessionIssuerView(updated), nil
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	logGlobalMutation(ctx, logger, authCtx, "update", "issuer", updated.ID.String())

	return mv.BuildRemoteSessionIssuerView(updated), nil
}

// DeleteGlobalIssuer soft-deletes a global remote_session_issuer, blocked when
// any global clients still reference it (the operator deletes the clients
// first). Mirrors the org-scoped DeleteIssuer.
func (s *Service) DeleteGlobalIssuer(ctx context.Context, payload *adminrsgen.DeleteGlobalIssuerPayload) error {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return err
	}

	issuerID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Take the advisory lock BEFORE the FOR UPDATE row lock below. Tenant client
	// creation acquires the advisory lock first and then locks the issuer row via
	// its client insert's FK KEY SHARE. Acquiring the row lock first here would
	// invert that order and deadlock: this delete would hold the issuer row and
	// wait for the advisory lock while a concurrent create holds the advisory lock
	// and waits for the row. Same order on both paths (advisory, then row) avoids
	// the cycle. The advisory lock also serializes the count-then-delete against
	// every client writer, tenant and global alike, so a client cannot be inserted
	// between the count and the delete.
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock Authorization Server for client binding").LogError(ctx, logger)
	}

	// Establish the issuer is global before counting clients or deleting, so a
	// non-global id returns NotFound rather than probing client counts. FOR
	// UPDATE also serializes this delete against a concurrent CreateGlobalClient,
	// which takes the same row lock.
	if _, err := txRepo.GetGlobalRemoteSessionIssuerByIDForUpdate(ctx, issuerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "global Authorization Server not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "get global Authorization Server").LogError(ctx, logger)
	}

	// Count all clients as the fail-safe (a delete must never strand a live
	// client), then split out the tenant-held ones. Tenant clients on a platform
	// issuer are owned by projects and organizations; they never appear in
	// ListGlobalRemoteSessionClientsByIssuerID, so a bare "delete the clients
	// first" would point a platform admin at clients they cannot see or remove.
	// Reporting the two counts distinctly tells them which blockers are theirs
	// (the global clients) and which belong to tenants.
	if err := guardEMABindingsForIssuer(ctx, txRepo, "", uuid.Nil, issuerID); err != nil {
		return err
	}

	clientCount, err := txRepo.CountRemoteSessionClientsByIssuerID(ctx, issuerID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count Clients").LogError(ctx, logger)
	}
	if clientCount > 0 {
		tenantCount, err := txRepo.CountTenantRemoteSessionClientsByIssuerID(ctx, issuerID)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "count tenant Clients").LogError(ctx, logger)
		}
		globalCount := clientCount - tenantCount
		// Name only the populations that actually block, so the message never
		// tells an admin to "delete the 0 global clients". The platform catalog
		// UI shows this verbatim, and an instruction that cannot be followed
		// reads as a bug in the delete rather than a fact about the data.
		switch {
		case tenantCount == 0:
			return oops.E(oops.CodeConflict, nil, "global Authorization Server has %d active global client(s); delete them here first", globalCount).LogError(ctx, logger)
		case globalCount == 0:
			return oops.E(oops.CodeConflict, nil, "global Authorization Server has %d active tenant-owned client(s); they must be removed by their owning organizations", tenantCount).LogError(ctx, logger)
		default:
			return oops.E(oops.CodeConflict, nil, "global Authorization Server has active clients: %d global, %d tenant-owned; delete the global client(s) here, tenant-owned clients must be removed by their owning organizations", globalCount, tenantCount).LogError(ctx, logger)
		}
	}
	trustedCount, err := txRepo.CountTrustedUserSessionIssuersByRemoteSessionIssuerID(ctx, issuerID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count MCP sign-ins that trust global issuer").LogError(ctx, logger)
	}
	if trustedCount > 0 {
		return oops.E(oops.CodeConflict, nil, "global Authorization Server is trusted by %d active tenant-owned MCP sign-in(s); they must be unlinked by their owning organizations", trustedCount).LogError(ctx, logger)
	}

	deleted, err := txRepo.DeleteGlobalRemoteSessionIssuer(ctx, issuerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "delete global Authorization Server").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	logGlobalMutation(ctx, logger, authCtx, "delete", "issuer", deleted.ID.String())

	return nil
}

// FetchGlobalIssuerMetadata fetches an outbound issuer's RFC 8414 metadata
// document and returns a draft suitable for CreateGlobalIssuer. Keyed by issuer
// URL, so no record need exist and nothing is persisted.
func (s *Service) FetchGlobalIssuerMetadata(ctx context.Context, payload *adminrsgen.FetchGlobalIssuerMetadataPayload) (*types.RemoteSessionIssuerDraft, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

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

// RefreshGlobalIssuerMetadata re-reads an existing global issuer's RFC 8414
// metadata document and persists the discovered values, returning the updated
// issuer alongside any warnings.
//
// Like every other global mutation this records a structured-log line rather
// than an auditlogs row, since audit_log.organization_id is NOT NULL and a
// global issuer belongs to no organization.
func (s *Service) RefreshGlobalIssuerMetadata(ctx context.Context, payload *adminrsgen.RefreshGlobalIssuerMetadataPayload) (*types.RemoteSessionIssuerRefresh, error) {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	issuerID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	// Read outside the transaction: discovery below is an upstream HTTP call
	// under a ten-second budget and must not hold a pooled connection. The
	// update re-asserts this row's identity — for a global issuer, that both
	// scope columns are still NULL — so a row that stopped being global aborts
	// the write instead of being written through.
	existing, err := repo.New(s.db).GetGlobalRemoteSessionIssuerByID(ctx, issuerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get global Authorization Server").LogError(ctx, logger)
	}

	params, warnings, err := refreshIssuerMetadata(ctx, logger, s.policy, s.jwksResolver, s.tunnels, existing, issuerHeaders{host: "", values: nil})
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
		return nil, oops.E(oops.CodeUnexpected, err, "lock global Authorization Server configuration").LogError(ctx, logger)
	}
	locked, err := txRepo.GetGlobalRemoteSessionIssuerByIDForUpdate(ctx, issuerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeConflict, err, "%s", refreshConflictMessage).LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock global Authorization Server").LogError(ctx, logger)
	}
	if !sameMetadataRefreshSnapshot(locked, existing) {
		return nil, oops.E(oops.CodeConflict, nil, "%s", refreshConflictMessage).LogError(ctx, logger)
	}

	if err := guardEMAEndpointRefresh(ctx, txRepo, locked, params); err != nil {
		return nil, err
	}

	updated, err := txRepo.UpdateRemoteSessionIssuerDiscoveredMetadata(ctx, params)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeConflict, err, "%s", refreshConflictMessage).LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update global Authorization Server discovered metadata").LogError(ctx, logger)
	}
	if err := validateTrustedIdentityProviderIssuerClients(ctx, txRepo, s.policy, locked, updated); err != nil {
		if errors.Is(err, ErrFederatedHostLookupUnavailable) {
			return nil, oops.E(oops.CodeUnavailable, err, "could not resolve the trusted identity provider's hosts; try again").LogError(ctx, logger)
		}
		if errors.Is(err, errTrustedIdentityProviderClientIneligible) {
			return nil, oops.E(oops.CodeBadRequest, err, "refreshed metadata would make a client ineligible for identity-provider login: %v", err).LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "validate clients after refreshing global Authorization Server").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Recorded as "update", matching the remote_session_issuer.update audit
	// action the project and org tiers emit for the same operation. The
	// before/after state a refresh produced is visible in the row itself.
	logGlobalMutation(ctx, logger, authCtx, "update", "issuer", updated.ID.String())

	return &types.RemoteSessionIssuerRefresh{
		Issuer:            mv.BuildRemoteSessionIssuerView(updated),
		DiscoveryWarnings: warnings,
	}, nil
}

// --- Tenant issuer convergence ---

// loadPlatformMigrationPair resolves a tenant source issuer and a global target
// issuer and validates the scope ladder between them. It is the platform-admin
// counterpart of loadMigrationPair: same sequence, different partitions. The
// source is loaded from the tenant partition across every organization, which
// only this surface may do, and the target strictly from the global one.
//
// forUpdate row-locks both for the rest of the transaction so a concurrent
// moveIssuer or updateIssuer cannot rewrite the scope or the endpoint metadata
// between validation and commit. Callers that lock must already hold the
// advisory locks from lockIssuersForMigration, which order the row locks so two
// concurrent migrations of the same pair cannot deadlock.
func loadPlatformMigrationPair(ctx context.Context, r *repo.Queries, logger *slog.Logger, sourceIDRaw, targetIDRaw string, forUpdate bool) (source, target repo.RemoteSessionIssuer, err error) {
	sourceID, err := uuid.Parse(sourceIDRaw)
	if err != nil {
		return source, target, oops.E(oops.CodeBadRequest, err, "invalid source issuer id").LogError(ctx, logger)
	}
	targetID, err := uuid.Parse(targetIDRaw)
	if err != nil {
		return source, target, oops.E(oops.CodeBadRequest, err, "invalid target issuer id").LogError(ctx, logger)
	}

	if sourceID == targetID {
		return source, target, oops.E(oops.CodeBadRequest, nil, "source and target issuer must differ").LogError(ctx, logger)
	}

	if forUpdate {
		source, err = r.GetTenantRemoteSessionIssuerByIDForUpdate(ctx, sourceID)
	} else {
		source, err = r.GetTenantRemoteSessionIssuerByID(ctx, sourceID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// The source query covers only the tenant partition, so a global issuer
			// id lands here. Say why rather than reporting a 404 for a row the admin
			// can see one page over in the platform catalog. The restriction is not
			// the scope ladder, which permits global to global: it is that the
			// preflight names the MCP servers attached to the source's clients, and
			// for a global source that list spans every organization on the platform.
			if _, globalErr := r.GetGlobalRemoteSessionIssuerByID(ctx, sourceID); globalErr == nil {
				return source, target, oops.E(oops.CodeBadRequest, nil, "source must be an organization- or project-level issuer; consolidating one global issuer onto another is not supported here").LogError(ctx, logger)
			}
			return source, target, oops.E(oops.CodeNotFound, err, "source Authorization Server not found").LogError(ctx, logger)
		}
		return source, target, oops.E(oops.CodeUnexpected, err, "get source Authorization Server").LogError(ctx, logger)
	}

	if forUpdate {
		target, err = r.GetGlobalRemoteSessionIssuerByIDForUpdate(ctx, targetID)
	} else {
		target, err = r.GetGlobalRemoteSessionIssuerByID(ctx, targetID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return source, target, oops.E(oops.CodeNotFound, err, "target global Authorization Server not found").LogError(ctx, logger)
		}
		return source, target, oops.E(oops.CodeUnexpected, err, "get target global Authorization Server").LogError(ctx, logger)
	}

	var scopeErr migrationScopeError
	if err := validateMigrationScope(source, target); errors.As(err, &scopeErr) {
		return source, target, oops.E(oops.CodeBadRequest, err, "%s", scopeErr.reason).LogError(ctx, logger)
	} else if err != nil {
		return source, target, oops.E(oops.CodeUnexpected, err, "validate migration scope").LogError(ctx, logger)
	}

	return source, target, nil
}

// ListGlobalIssuerConvergenceCandidates lists the tenant issuers that name the same
// outbound authorization server as a given global issuer, so a platform admin
// can see who could be consolidated onto the shared catalog entry.
func (s *Service) ListGlobalIssuerConvergenceCandidates(ctx context.Context, payload *adminrsgen.ListGlobalIssuerConvergenceCandidatesPayload) (*adminrsgen.ListIssuerConvergenceCandidatesResult, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	targetID, err := uuid.Parse(payload.TargetID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid target issuer id").LogError(ctx, logger)
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, logger)
	}

	r := repo.New(s.db)

	target, err := r.GetGlobalRemoteSessionIssuerByID(ctx, targetID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get global Authorization Server").LogError(ctx, logger)
	}

	// A stored issuer URL that does not parse is matched only by its exact
	// spelling. Widening a lookup on a value that could not be understood risks
	// offering a candidate that names a different upstream, and the parity guard
	// compares the same two values the same way.
	issuers := []string{target.Issuer}
	if canonical, canonicalErr := issuerurl.Parse(target.Issuer); canonicalErr == nil {
		issuers = canonical.MatchCandidates()
	}

	rows, err := r.ListTenantRemoteSessionIssuersByIssuerURL(ctx, repo.ListTenantRemoteSessionIssuersByIssuerURLParams{
		Issuers:    issuers,
		Cursor:     cursor,
		LimitValue: limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list tenant Authorization Servers by issuer url").LogError(ctx, logger)
	}

	items := make([]*adminrsgen.IssuerConvergenceCandidate, 0, len(rows))
	for _, row := range rows {
		candidate := row.RemoteSessionIssuer
		items = append(items, &adminrsgen.IssuerConvergenceCandidate{
			Issuer: mv.BuildRemoteSessionIssuerView(candidate),
			// Falls back to the owning project's organization, so a legacy
			// project-scoped issuer that predates organization_id on this table
			// still names the tenant it belongs to.
			OrganizationID:   row.OwnerOrganizationID,
			OrganizationName: row.OrganizationName,
			ClientCount:      int(row.ClientCount),
			// Both are pure functions of the two issuer records, so the listing can
			// explain a near-miss without the per-candidate queries the full
			// preflight needs.
			EndpointMismatches: issuerFieldMismatchViews(endpointMismatches(candidate, target)),
			Warnings:           issuerFieldMismatchViews(migrationWarnings(candidate, target)),
		})
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].RemoteSessionIssuer.ID.String()
		nextCursor = &c
	}

	return &adminrsgen.ListIssuerConvergenceCandidatesResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// GetGlobalIssuerMigratePreflight reports what consolidating a tenant issuer
// onto a global one would do, and every blocker that would make it fail, so the
// confirmation dialog is authoritative before the mutation runs.
func (s *Service) GetGlobalIssuerMigratePreflight(ctx context.Context, payload *adminrsgen.GetGlobalIssuerMigratePreflightPayload) (*adminrsgen.IssuerMigratePreflight, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	r := repo.New(s.db)

	source, target, err := loadPlatformMigrationPair(ctx, r, logger, payload.SourceID, payload.TargetID, false)
	if err != nil {
		return nil, err
	}

	preflight, err := s.buildMigratePreflight(ctx, s.db, source, target)
	if err != nil {
		return nil, issuerHeadersError(ctx, logger, err, "build Authorization Server migrate preflight")
	}

	// Reported so the dialog can say that a successful migration is effectively
	// one-way: migrated clients stay tenant-owned, and DeleteGlobalIssuer refuses
	// while any tenant-owned client references the issuer, which only the owning
	// organizations can clear.
	targetTenantClients, err := r.CountTenantRemoteSessionClientsByIssuerID(ctx, target.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count tenant Clients on target issuer").LogError(ctx, logger)
	}

	return &adminrsgen.IssuerMigratePreflight{
		EmaBindingCount:               int(preflight.emaBindingCount),
		ClientCount:                   int(preflight.clientCount),
		McpServerNames:                preflight.mcpServerNames,
		EndpointMismatches:            issuerFieldMismatchViews(preflight.endpointMismatches),
		ConflictingMcpServerNames:     preflight.conflictingMcpServerNames,
		Warnings:                      issuerFieldMismatchViews(preflight.warnings),
		TrustedUserSessionIssuerCount: int(preflight.trustedUserSessionIssuerCount),
		CanMigrate:                    preflight.canMigrate(),
		TargetTenantClientCount:       int(targetTenantClients),
	}, nil
}

// MigrateToGlobalIssuer consolidates one organization's issuer onto a global one:
// every active client is re-pointed onto the target and the now-empty source is
// soft-deleted, in one transaction. Outbound sessions reference the client rather
// than the issuer, so they survive the re-point untouched and no user
// re-authenticates.
//
// Re-pointing strictly precedes the soft-delete because the runtime resolution
// query filters `i.deleted IS FALSE`: a client left on a tombstoned issuer stops
// resolving. Holding both in one transaction removes the window entirely.
//
// Like every other platform-admin mutation this records a structured-log line
// rather than an auditlogs row.
func (s *Service) MigrateToGlobalIssuer(ctx context.Context, payload *adminrsgen.MigrateToGlobalIssuerPayload) (*adminrsgen.MigrateRemoteSessionIssuerResult, error) {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	// Reject a malformed or self-referential request before opening a
	// transaction, so a rejected call never occupies a pooled connection. The
	// loaders below parse these again, which is cheap and keeps them usable on
	// their own.
	if _, err := uuid.Parse(payload.SourceID); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid source issuer id").LogError(ctx, logger)
	}
	if _, err := uuid.Parse(payload.TargetID); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid target issuer id").LogError(ctx, logger)
	}
	if payload.SourceID == payload.TargetID {
		return nil, oops.E(oops.CodeBadRequest, nil, "source and target issuer must differ").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Establish that both issuers exist and sit in the partitions this surface
	// accepts before taking any lock, so a bad id can never advisory-lock a row.
	source, target, err := loadPlatformMigrationPair(ctx, txRepo, logger, payload.SourceID, payload.TargetID, false)
	if err != nil {
		return nil, err
	}

	// Serialize against a concurrent client attach on either issuer before
	// reading the conflict set, so the set we act on cannot go stale under us.
	// Nothing in the schema enforces the one-client-per-(user_session_issuer,
	// remote_session_issuer) invariant, so this advisory lock is the only thing
	// standing between a racing attach and a duplicate binding. Taken before the
	// row locks below, matching every other writer on these tables.
	if err := lockIssuersForMigration(ctx, txRepo, source.ID, target.ID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock issuers for migration").LogError(ctx, logger)
	}

	// Re-read both issuers under a row lock and re-validate. The advisory lock
	// above only serializes writers that take it, and neither moveIssuer (which
	// rewrites project_id) nor updateIssuer (which rewrites the endpoints) does.
	source, target, err = loadPlatformMigrationPair(ctx, txRepo, logger, payload.SourceID, payload.TargetID, true)
	if err != nil {
		return nil, err
	}

	clientsMigrated, err := s.runIssuerMigration(ctx, dbtx, logger, source, target)
	if err != nil {
		return nil, err
	}

	// The source now has no active clients, so the delete guard that the
	// tenant-facing deletes apply is satisfied by construction.
	deleted, err := txRepo.DeleteTenantRemoteSessionIssuer(ctx, source.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "soft-delete migrated Authorization Server").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// A legacy project-scoped issuer carries no organization_id of its own, so
	// resolve it from the owning project rather than logging a blank tenant for
	// the very rows convergence most often touches.
	affectedOrganizationID := conv.FromPGTextOrEmpty[string](deleted.OrganizationID)
	if affectedOrganizationID == "" && deleted.ProjectID.Valid {
		if orgID, err := repo.New(s.db).GetProjectOrganizationID(ctx, deleted.ProjectID.UUID); err != nil {
			// The migration has already committed; an unresolvable owner degrades
			// the log rather than the outcome.
			logger.WarnContext(ctx, "could not resolve owning organization for migrated issuer", attr.SlogError(err))
		} else {
			affectedOrganizationID = orgID
		}
	}

	// This log line is the only durable record of the operation, and unlike every
	// other global mutation it rewrote a specific organization's rows. Carry
	// enough to answer "what did we do to whom, and how much moved" without
	// having to resolve the now soft-deleted source row: the affected
	// organization, the target that absorbed the clients, and the count.
	logGlobalMutation(ctx, logger.With(
		attr.SlogOrganizationID(affectedOrganizationID),
		attr.SlogRemoteSessionIssuerID(target.ID.String()),
		attr.SlogRemoteSessionClientMigratedCount(clientsMigrated),
	), authCtx, "migrate", "issuer", deleted.ID.String())

	return &adminrsgen.MigrateRemoteSessionIssuerResult{
		Issuer:          mv.BuildRemoteSessionIssuerView(target),
		ClientsMigrated: int(clientsMigrated),
		SourceDeleted:   true,
	}, nil
}

// --- Global clients ---

// CreateGlobalClient registers a global remote_session_client under an existing
// global issuer, reusing CreateRemoteSessionClient with NULL scoping. Global
// clients carry no user_session_issuer attachments.
func (s *Service) CreateGlobalClient(ctx context.Context, payload *adminrsgen.CreateGlobalClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	issuerID, err := uuid.Parse(payload.RemoteSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_issuer_id").LogError(ctx, logger)
	}

	clientID := strings.TrimSpace(payload.ClientID)
	if clientID == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_id is required").LogError(ctx, logger)
	}

	// An absent or blank secret leaves the client without one.
	hasSecret := payload.ClientSecret != nil && strings.TrimSpace(*payload.ClientSecret) != ""

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Reject an issuer that isn't global so a global client can't be registered
	// against a project- or org-scoped issuer. FOR UPDATE serializes this insert
	// against a concurrent DeleteGlobalIssuer, which takes the same lock before
	// counting clients.
	if _, err := txRepo.GetGlobalRemoteSessionIssuerByIDForUpdate(ctx, issuerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get global Authorization Server").LogError(ctx, logger)
	}

	if err := refuseGlobalPrivateKeyJWT(payload.TokenEndpointAuthMethod); err != nil {
		return nil, err
	}

	created, err := txRepo.CreateRemoteSessionClient(ctx, repo.CreateRemoteSessionClientParams{
		ForwardClientName:               false,
		ProjectID:                       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OrganizationID:                  pgtype.Text{String: "", Valid: false},
		RemoteSessionIssuerID:           issuerID,
		ClientID:                        clientID,
		ClientIDIssuedAt:                conv.ToPGTimestamptz(time.Now().UTC()),
		ClientSecretExpiresAt:           pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		TokenEndpointAuthMethod:         conv.PtrToPGText(payload.TokenEndpointAuthMethod),
		TokenEndpointAuthAudienceFormat: pgtype.Text{String: "", Valid: false},
		Scope:                           payload.Scope,
		Audience:                        conv.PtrToPGText(payload.Audience),
		LegacyCallbackUrl:               false,
		JsonWebKeySetID:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		IdentityProviderConnectionID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		// Global clients are shared across organizations and stay on the
		// pinned outbound callback origin.
		CallbackBaseUrl: pgtype.Text{String: "", Valid: false},
		// Global clients have no organization, so the credential_owner
		// constraint keeps them subject.
		GrantTypes:      nil,
		CredentialOwner: pgtype.Text{String: "", Valid: false},
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create global Client").LogError(ctx, logger)
	}

	if hasSecret {
		created, err = s.secrets.Set(ctx, dbtx, created.ID, clientOwner(created), []byte(*payload.ClientSecret), created.ClientSecretExpiresAt)
		if err != nil {
			return nil, clientSecretWriteError(ctx, logger, err)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	logGlobalMutation(ctx, logger, authCtx, "create", "client", created.ID.String())

	return mv.BuildGlobalRemoteSessionClientView(created), nil
}

// ListGlobalClients lists the global clients registered with a global issuer.
func (s *Service) ListGlobalClients(ctx context.Context, payload *adminrsgen.ListGlobalClientsPayload) (*adminrsgen.ListRemoteSessionClientsResult, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	issuerID, err := uuid.Parse(payload.RemoteSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_issuer_id").LogError(ctx, logger)
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, logger)
	}

	rows, err := repo.New(s.db).ListGlobalRemoteSessionClientsByIssuerID(ctx, repo.ListGlobalRemoteSessionClientsByIssuerIDParams{
		RemoteSessionIssuerID: issuerID,
		Cursor:                cursor,
		LimitValue:            limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list global Clients").LogError(ctx, logger)
	}

	items := make([]*types.RemoteSessionClient, 0, len(rows))
	for _, row := range rows {
		items = append(items, mv.BuildGlobalRemoteSessionClientView(row))
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].ID.String()
		nextCursor = &c
	}

	return &adminrsgen.ListRemoteSessionClientsResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// GetGlobalClient resolves a global client by id.
func (s *Service) GetGlobalClient(ctx context.Context, payload *adminrsgen.GetGlobalClientPayload) (*types.RemoteSessionClient, error) {
	_, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	client, err := repo.New(s.db).GetGlobalRemoteSessionClientByID(ctx, clientID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get global Client").LogError(ctx, logger)
	}

	return mv.BuildGlobalRemoteSessionClientView(client), nil
}

// UpdateGlobalClient patches a global client's non-issuer fields, rotating the
// client secret when supplied.
func (s *Service) UpdateGlobalClient(ctx context.Context, payload *adminrsgen.UpdateGlobalClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return nil, err
	}

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	// A rotated client secret replaces the stored one; an absent secret leaves
	// it untouched.
	newSecret := payload.ClientSecret != nil
	if newSecret && strings.TrimSpace(*payload.ClientSecret) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_secret cannot be empty").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	if err := refuseGlobalPrivateKeyJWT(payload.TokenEndpointAuthMethod); err != nil {
		return nil, err
	}

	// Ownership is immutable. Authorize with the global-only lookup before
	// the EMA guard takes its ID-only row lock.
	if _, err := repo.New(dbtx).GetGlobalRemoteSessionClientByID(ctx, clientID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get global Client").LogError(ctx, logger)
	}

	if err := guardEMABindingsForClient(ctx, repo.New(dbtx), "", uuid.Nil, clientID); err != nil {
		return nil, err
	}

	updated, err := repo.New(dbtx).UpdateGlobalRemoteSessionClient(ctx, repo.UpdateGlobalRemoteSessionClientParams{
		TokenEndpointAuthMethod:         conv.PtrToPGText(payload.TokenEndpointAuthMethod),
		TokenEndpointAuthAudienceFormat: pgtype.Text{String: "", Valid: false},
		Scope:                           payload.Scope,
		Audience:                        conv.PtrToPGText(payload.Audience),
		// Global clients were never registered under the legacy callback URL.
		LegacyCallbackUrl: pgtype.Bool{Bool: false, Valid: false},
		ID:                clientID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "global Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update global Client").LogError(ctx, logger)
	}

	// Global clients carry no issuer-reported secret expiry.
	if newSecret {
		updated, err = s.secrets.Set(ctx, dbtx, updated.ID, clientOwner(updated), []byte(*payload.ClientSecret), pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false})
		if err != nil {
			return nil, clientSecretWriteError(ctx, logger, err)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	logGlobalMutation(ctx, logger, authCtx, "update", "client", updated.ID.String())

	return mv.BuildGlobalRemoteSessionClientView(updated), nil
}

// DeleteGlobalClient soft-deletes a global client and cascades the
// remote_sessions minted against it.
func (s *Service) DeleteGlobalClient(ctx context.Context, payload *adminrsgen.DeleteGlobalClientPayload) error {
	authCtx, logger, err := authorizeGlobalOperation(ctx, s.logger)
	if err != nil {
		return err
	}

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// A platform-global client is reachable from several organizations. Both
	// the discovery and each organization's scopes precede the first mutation,
	// so they are held before any row lock is taken. Organizations are taken
	// in a fixed order: two deletions reaching the same pair must not take
	// them in opposite orders.
	affected, err := serversLosingGlobalClient(ctx, dbtx, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list servers losing the global client").LogError(ctx, logger)
	}
	bindingServers, err := ReadGlobalClientBindingServers(ctx, dbtx, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "read servers on the global client's issuers").LogError(ctx, logger)
	}
	organizationIDs := slices.Sorted(maps.Keys(affected))
	for _, organizationID := range bindingServers.Organizations() {
		if !slices.Contains(organizationIDs, organizationID) {
			organizationIDs = append(organizationIDs, organizationID)
		}
	}
	slices.Sort(organizationIDs)
	for _, organizationID := range organizationIDs {
		scope := affected[organizationID]
		projects := slices.Clone(scope.projects)
		for _, projectID := range bindingServers.Projects(organizationID) {
			if !slices.Contains(projects, projectID) {
				projects = append(projects, projectID)
			}
		}
		if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, organizationID, projects); err != nil {
			return oops.E(oops.CodeUnexpected, err, "lock auth client writer scope").LogError(ctx, logger)
		}
		if err := authclientbackfill.PreflightServerAssociationsWithRegistrations(ctx, dbtx, organizationID, scope.servers, []uuid.UUID{clientID}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "lock auth client scope of the affected servers").LogError(ctx, logger)
		}
	}

	// Ownership is immutable. Authorize with the global-only lookup before
	// the EMA guard takes its ID-only row lock.
	if _, err := repo.New(dbtx).GetGlobalRemoteSessionClientByID(ctx, clientID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "get global Client").LogError(ctx, logger)
	}

	if err := guardEMABindingsForClient(ctx, txRepo, "", uuid.Nil, clientID); err != nil {
		return err
	}
	if err := recheckGlobalClientAssociationScope(ctx, dbtx, clientID, affected); err != nil {
		return err.LogWarn(ctx, logger)
	}

	deleted, err := txRepo.DeleteGlobalRemoteSessionClient(ctx, clientID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "delete global Client").LogError(ctx, logger)
	}

	if err := txRepo.RetirePrincipalAttachmentsForDeletedRegistration(ctx, repo.RetirePrincipalAttachmentsForDeletedRegistrationParams{ID: deleted.ID, OrganizationID: conv.ToPGTextEmpty(""), ProjectID: deleted.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "retire principal attachments for deleted client").LogError(ctx, logger)
	}

	cascaded, err := txRepo.SoftDeleteRemoteSessionsByClientID(ctx, repo.SoftDeleteRemoteSessionsByClientIDParams{EndedReason: EndedReasonRegistrationDeleted.stored(), RemoteSessionClientID: deleted.ID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "soft-delete dependent Authorization Server sessions").LogError(ctx, logger)
	}

	if _, err := upstreamclientsrepo.New(dbtx).RemoveGlobalClientAssociations(ctx, deleted.ID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "remove deleted client's mcp server associations").LogError(ctx, logger)
	}
	for _, organizationID := range organizationIDs {
		if err := authclientbackfill.SyncServerAssociations(ctx, dbtx, organizationID, affected[organizationID].servers...); err != nil {
			return oops.E(oops.CodeUnexpected, err, "sync auth clients of the global client's servers").LogError(ctx, logger)
		}
	}
	if err := txRepo.RetireOffersForDeletedRegistration(ctx, repo.RetireOffersForDeletedRegistrationParams{ID: deleted.ID, OrganizationID: conv.ToPGTextEmpty(""), ProjectID: deleted.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "retire typed offers for deleted client").LogError(ctx, logger)
	}
	if err := bindingServers.Derive(ctx, dbtx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "derive Authorization Server of the global client's servers").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Deleting the client cascaded a soft-delete to its sessions, so their
	// outbound tokens are revoked on the same best-effort terms as an explicit
	// revoke: post-commit, bounded, never surfaced to the caller.
	s.revoker.RevokeAllDetached(ctx, revokedCredentials(cascaded))

	logGlobalMutation(ctx, logger, authCtx, "delete", "client", deleted.ID.String())

	return nil
}

// globalClientScope is one organization's servers losing a global client and
// the projects they sit in, which its writer scope has to name.
type globalClientScope struct {
	servers  []uuid.UUID
	projects []uuid.UUID
}

// serversLosingGlobalClient is every live MCP server associated with a
// platform-global client, grouped by the organization that owns it.
// Tombstoned associations are included so an earlier partial removal is
// repaired rather than left behind. The
// removal spans organizations and reports only a count, so the ids are read
// first and each organization's typed records are decided again on its own.
// recheckGlobalClientAssociationScope confirms the servers discovered before
// the scopes were taken are still the servers this deletion will remove.
// Associating a server with the client takes a key-share lock on its row, so
// once the EMA guard holds that row the set can no longer change; this catches
// one that committed in the window before it. Removing it without re-deciding
// it would leave the typed link behind, so the caller retries on the fresh set.
func recheckGlobalClientAssociationScope(ctx context.Context, dbtx pgx.Tx, clientID uuid.UUID, discovered map[string]globalClientScope) *oops.ShareableError {
	current, err := serversLosingGlobalClient(ctx, dbtx, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "re-list servers losing the global client")
	}
	if len(current) != len(discovered) {
		return oops.E(oops.CodeConflict, nil, "this client's MCP servers changed while it was being deleted; reload and retry")
	}
	for organizationID, scope := range current {
		if !slices.Equal(discovered[organizationID].servers, scope.servers) {
			return oops.E(oops.CodeConflict, nil, "this client's MCP servers changed while it was being deleted; reload and retry")
		}
	}
	return nil
}

func serversLosingGlobalClient(ctx context.Context, dbtx pgx.Tx, clientID uuid.UUID) (map[string]globalClientScope, error) {
	rows, err := upstreamclientsrepo.New(dbtx).ListServersAssociatedWithClient(ctx, upstreamclientsrepo.ListServersAssociatedWithClientParams{
		RemoteSessionClientID: clientID,
		OrganizationID:        pgtype.Text{String: "", Valid: false},
	})
	if err != nil {
		return nil, fmt.Errorf("list servers losing global client: %w", err)
	}
	affected := map[string]globalClientScope{}
	seen := map[string]map[uuid.UUID]bool{}
	for _, row := range rows {
		scope := affected[row.OrganizationID]
		scope.servers = append(scope.servers, row.McpServerID)
		if seen[row.OrganizationID] == nil {
			seen[row.OrganizationID] = map[uuid.UUID]bool{}
		}
		if !seen[row.OrganizationID][row.ProjectID] {
			seen[row.OrganizationID][row.ProjectID] = true
			scope.projects = append(scope.projects, row.ProjectID)
		}
		affected[row.OrganizationID] = scope
	}
	return affected, nil
}
