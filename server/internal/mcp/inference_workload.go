package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
)

// InferenceResource is an explicit, inference-only OAuth resource. It is never
// a default resource and cannot be presented at an MCP endpoint.
const InferenceResource = "urn:speakeasy:inference"

func encodeInferenceWorkloadPolicy(projectID uuid.UUID, version runtimepolicy.DelegatedPolicyVersion) ([]byte, error) {
	policy, err := runtimepolicy.NewDelegatedPolicy(version, []authz.Grant{{
		PrincipalUrn: "",
		Inferred:     false,
		Scope:        authz.ScopeInferenceExecute,
		Selector:     authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindInference, authz.SelectorKeyResourceID: authz.WildcardResource, authz.SelectorKeyProjectID: projectID.String()},
	}})
	if err != nil {
		return nil, fmt.Errorf("construct inference workload policy: %w", err)
	}
	encoded, err := runtimepolicy.EncodeDelegatedPolicy(version, policy)
	if err != nil {
		return nil, fmt.Errorf("encode inference workload policy: %w", err)
	}
	return encoded, nil
}

func (s *Service) handleInferenceWorkloadGrant(ctx context.Context, w http.ResponseWriter, r *http.Request, issuer *sharedIssuer) error {
	logger := issuer.logger
	if refused, err := s.refuseUnservedWorkloadGrant(ctx, w, r, extractClientCredentials(r), logger); refused {
		return err
	}
	projectID, err := uuid.Parse(r.PostForm.Get("project_id"))
	shared := issuer.authorizationServer
	if err != nil || len(r.PostForm["project_id"]) != 1 || projectID == uuid.Nil {
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidTarget, "a project in the authorization issuer's tenancy is required")
	}
	assertion := r.PostForm.Get(oauthwire.ParamAssertion)
	if assertion == "" {
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "assertion is required")
	}
	urls, err := shared.urls()
	if err != nil {
		return fmt.Errorf("exchange workload inference: %w", err)
	}
	// Authenticate before looking up the project, as the platform grant does. The
	// requested project selects project-tier admission and is checked below.
	presented, err := admitWorkloadAssertion(ctx, s.workloadGrant, workloadTenancy{OrganizationID: issuer.organizationID, ProjectID: projectID, UserSessionIssuerID: shared.issuerID}, []string{urls.Issuer, urls.Token}, assertion)
	if err != nil && !presented.signatureVerified {
		return s.refuseUnverifiedWorkloadGrant(ctx, w, logger, presented, err)
	}
	subject := urn.NewWorkloadSubject(presented.issuerID, presented.subject)
	t := s.trackSharedWorkloadGrant(r, issuer, presented, subject)
	defer t.Finish(ctx)
	if err != nil {
		refuseWorkloadGrantRow(ctx, t, err)
		return s.writeWorkloadGrantRefusal(ctx, w, logger, presented, err)
	}
	if shared.projectID != uuid.Nil && shared.projectID != projectID {
		t.Refuse(ctx, mcpconnectionattempts.CodeResourceMismatch, mcpconnectionattempts.Detail("project_outside_issuer"))
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidTarget, "a project in the authorization issuer's tenancy is required")
	}
	project, err := projectsrepo.New(s.db).GetProjectByID(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && project.OrganizationID != issuer.organizationID) {
		t.Refuse(ctx, mcpconnectionattempts.CodeResourceMismatch, mcpconnectionattempts.Detail("project_outside_issuer"))
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidTarget, "a project in the authorization issuer's tenancy is required")
	}
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return fmt.Errorf("exchange workload inference: %w", err)
	}
	// This new audience has no legacy consumers. Its inference-only ceiling
	// uses version 6 without advancing issuance for existing MCP credentials.
	// Older replicas reject this audience rather than interpreting its grants.
	version := runtimepolicy.InferenceIssuedPolicyVersion
	grants, err := encodeInferenceWorkloadPolicy(projectID, version)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return fmt.Errorf("exchange workload inference: %w", err)
	}
	credential := workloadSessionCredential{DerivesPolicyAtAdmission: false, DelegatedGrants: grants, DelegatedGrantsVersion: int32(version)}
	session := workloadSessionIssuance(workloadSessionTarget{userSessionIssuerID: shared.issuerID, projectID: projectID, organizationID: issuer.organizationID, issuer: shared.issuer, audience: InferenceResource}, subject, credential)
	// The session row inherits its issuer tenancy (organization issuers have
	// no project_id). Persist the exact target in the immutable resource and
	// ceiling so completion never takes tenancy from caller headers.
	session.Resource = InferenceResource + ":" + projectID.String()
	return s.issueWorkloadGrantSession(ctx, w, logger, workloadGrantIssuance{client: nil, beforeCommit: nil, tracker: t, presented: presented, credential: credential, projectID: &projectID, endpoint: nil, session: session, choosesUpstream: false, requestedAuthClients: nil, recordsSignIn: false})
}

// AuthorizeWorkloadInference implements the completion-only authentication
// boundary. Unverified claims are used solely to select this validator; every
// identity, tenant, ceiling and expiry is subsequently verified and read live.
func (s *Service) AuthorizeWorkloadInference(ctx context.Context, token string) (context.Context, bool, error) {
	claims := &jwt.RegisteredClaims{} //nolint:exhaustruct_v5 // ParseUnverified populates routing hints; validation below establishes authority
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
		return ctx, false, nil
	}
	inference := false
	for _, audience := range claims.Audience {
		if s.serverURL != nil {
			origin := requestorigin.URLOrigin(s.serverURL.String())
			prefix := origin + "/chat/completions?project_id="
			if strings.HasPrefix(audience, prefix) {
				if len(claims.Audience) != 1 || origin == "" || requestorigin.URLOrigin(requestorigin.BaseURL(ctx, origin)) != origin {
					return ctx, true, oops.C(oops.CodeUnauthorized)
				}
				authorized, handled, err := s.directInference(ctx, token, audience, prefix)
				if failure, ok := errors.AsType[*workloadGrantError](err); ok && failure.retryAfter > 0 {
					ratelimit.SetRetryAfter(ctx, failure.retryAfter)
				}
				return authorized, handled, err
			}
		}
		if audience == InferenceResource {
			inference = true
		}
	}
	if !inference {
		return ctx, false, nil
	}
	denied := func() (context.Context, bool, error) { return ctx, true, oops.C(oops.CodeUnauthorized) }
	session, err := s.userSessionSigner.ValidateExactAudienceBearer(ctx, token, InferenceResource, s.chatSessionsManager)
	if err != nil {
		if errors.Is(err, sessiontokens.ErrRevocationUnavailable) {
			return ctx, true, oops.E(oops.CodeUnexpected, err, "inference credential validation unavailable")
		}
		return ctx, true, oops.E(oops.CodeUnauthorized, err, "invalid inference credential")
	}
	if session.Subject().Kind != urn.SessionSubjectKindWorkload {
		return denied()
	}
	issuerURL, err := url.Parse(session.Issuer())
	if err != nil {
		return denied()
	}
	issuerID, err := uuid.Parse(path.Base(issuerURL.Path))
	if err != nil {
		return denied()
	}
	queries := usersessionsrepo.New(s.db)
	issuer, err := queries.GetSharedUserSessionIssuerByID(ctx, issuerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return denied()
	}
	if err != nil {
		return ctx, true, fmt.Errorf("authorize workload inference: %w", err)
	}
	if !authserver.IssuerInSharedMode(issuer.UserSessionIssuer) {
		return denied()
	}
	shared, err := s.sharedAuthorizationServerFor(issuer.UserSessionIssuer)
	if err != nil || shared.issuer != session.Issuer() {
		return denied()
	}
	row, err := queries.GetUserSessionByJTI(ctx, usersessionsrepo.GetUserSessionByJTIParams{UserSessionIssuerID: issuerID, Jti: session.JTI()})
	if errors.Is(err, pgx.ErrNoRows) {
		return denied()
	}
	if err != nil {
		return ctx, true, fmt.Errorf("authorize workload inference: %w", err)
	}
	if !row.OrganizationID.Valid || row.OrganizationID.String != issuer.ResolvedOrganizationID || !row.Resource.Valid || !strings.HasPrefix(row.Resource.String, InferenceResource+":") || row.UserSessionClientID.Valid || !row.ExpiresAt.Valid || !time.Now().Before(row.ExpiresAt.Time) || !row.RefreshExpiresAt.Valid || !time.Now().Before(row.RefreshExpiresAt.Time) {
		return denied()
	}
	projectID, err := uuid.Parse(strings.TrimPrefix(row.Resource.String, InferenceResource+":"))
	if err != nil || projectID == uuid.Nil || (row.ProjectID.Valid && row.ProjectID.UUID != projectID) {
		return denied()
	}
	if shared.projectID != uuid.Nil && shared.projectID != projectID {
		return denied()
	}
	project, err := projectsrepo.New(s.db).GetProjectByID(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return denied()
	}
	if err != nil {
		return ctx, true, fmt.Errorf("authorize workload inference: %w", err)
	}
	if project.OrganizationID != issuer.ResolvedOrganizationID {
		return denied()
	}
	credential, err := checkWorkloadSessionCredential(issuer.ResolvedOrganizationID, session.Subject(), row.SubjectUrn, row.OrganizationID, row.DelegatedGrants, row.DelegatedGrantsVersion, func(version runtimepolicy.DelegatedPolicyVersion) ([]byte, error) {
		return encodeInferenceWorkloadPolicy(projectID, version)
	})
	if err != nil {
		return denied()
	}
	authCtx, err := s.sessionAuthContext(ctx, issuer.ResolvedOrganizationID, &projectID, session.JTI())
	// The token is valid, so the caller is told why it is refused rather
	// than challenged to authenticate again.
	if errors.Is(err, errOrganizationDisabled) {
		return ctx, true, oops.E(oops.CodeForbidden, err, "this organization is disabled, please reach out to support@speakeasy.com for more information")
	}
	if err != nil {
		return ctx, true, fmt.Errorf("authorize workload inference: %w", err)
	}
	authCtx.ProjectSlug = &project.Slug
	workloadIssuerID, externalSubject, err := session.Subject().Workload()
	if err != nil {
		return denied()
	}
	admitted, err := workloadidentity.IsAdmitted(ctx, s.db, workloadidentity.AdmissionParams{OrganizationID: issuer.ResolvedOrganizationID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, WorkloadIssuerID: workloadIssuerID, Subject: externalSubject})
	if err != nil {
		return ctx, true, fmt.Errorf("authorize workload inference: %w", err)
	}
	if !admitted {
		return denied()
	}
	ctx = contextvalues.WithAuthenticatedActor(ctx, authCtx, urn.NewWorkloadPrincipal(workloadIssuerID, externalSubject))
	ctx, err = s.admitWorkloadSession(ctx, issuer.ResolvedOrganizationID, session.Subject(), credential)
	if err != nil {
		return ctx, true, fmt.Errorf("authorize workload inference: %w", err)
	}
	if err := s.authz.Require(ctx, authz.InferenceExecuteCheck(projectID.String())); err != nil {
		return ctx, true, fmt.Errorf("authorize workload inference: %w", err)
	}
	return ctx, true, nil
}
