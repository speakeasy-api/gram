package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	tokenrepo "github.com/speakeasy-api/gram/server/internal/auth/assistanttokens/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/urn"
	assertioncore "github.com/speakeasy-api/gram/server/internal/usersessions/assertion"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
)

type directWorkloadDigest [sha256.Size]byte

type verifiedDirectWorkload struct {
	tenancy   workloadTenancy
	audience  string
	presented presentedWorkload
}

type directClaims struct {
	expiresAt time.Time
	actorUID  string
}

// A recognized but invalid direct presentation must still be challenged as
// invalid_token. Only successful verification can give these claims authority.
func directWorkloadClaims(raw, audience string) *directClaims {
	token, err := assertioncore.ParseSigned(raw, workloadAssertionMaxBytes)
	if err != nil {
		return nil
	}
	var claims jwt.Claims
	var fields map[string]json.RawMessage
	if err := token.UnsafeClaimsWithoutVerification(&claims, &fields); err != nil || !slices.Contains(claims.Audience, audience) {
		return nil
	}
	invalid := &directClaims{expiresAt: time.Time{}, actorUID: ""}
	if len(claims.Audience) != 1 || strings.HasPrefix(claims.Subject, "worker-for-actor/") || fields["worker-for-actor.ate.dev"] != nil {
		return invalid
	}
	// go-jose's NumericDate discards the fractional part. Use the signed
	// timestamp for the stricter (no clock skew) direct expiry check.
	var exp float64
	if json.Unmarshal(fields["exp"], &exp) != nil {
		return invalid
	}
	seconds, frac := math.Modf(exp)
	c := &directClaims{expiresAt: time.Unix(int64(seconds), int64(frac*1e9)), actorUID: ""}
	if actor := fields["actor.ate.dev"]; actor != nil || strings.HasPrefix(claims.Subject, "actor/") {
		var a map[string]json.RawMessage
		var space, name string
		if json.Unmarshal(actor, &a) != nil || json.Unmarshal(a["atespace"], &space) != nil || json.Unmarshal(a["actorName"], &name) != nil || json.Unmarshal(a["actorUID"], &c.actorUID) != nil {
			return invalid
		}
		if c.actorUID == "" || space == "" || name == "" || strings.ContainsAny(space+name, "/") || claims.Subject != "actor/"+space+"/"+name {
			return invalid
		}
	}
	return c
}

func directAdmissionError(err error) error {
	failure, ok := errors.AsType[*workloadGrantError](err)
	if !ok {
		return fmt.Errorf("%w: %w", errWorkloadSessionAdmissionLoad, err)
	}
	switch failure.outcome {
	case workloadGrantRefused:
		return errCredentialRejected
	case workloadGrantRateLimited:
		return oops.E(oops.CodeRateLimitExceeded, err, "workload verification rate limit exceeded")
	default:
		return oops.E(oops.CodeUnavailable, err, issuerGateCheckUnavailableMessage)
	}
}

func (s *Service) verifyDirect(ctx context.Context, tenancy workloadTenancy, audience, raw string) (presentedWorkload, error) {
	// Keep the exchange verifier and JWKS policy, but independent lookup limits.
	grant := *s.workloadGrant
	grant.issuers = s.directIssuers
	presented, err := admitWorkloadAssertion(ctx, &grant, tenancy, []string{audience}, raw)
	if err != nil {
		return presented, directAdmissionError(err)
	}
	if !presented.allowAssertionReuse {
		return presented, errCredentialRejected
	}
	return presented, nil
}

// Cache only verified presentations. Trust configuration, exact admission,
// assignment, owner eligibility and permissions remain live on every call.
func (s *Service) authenticateDirectWorkload(ctx context.Context, raw, audience string, c *directClaims, tenancy workloadTenancy, credential workloadSessionCredential) (context.Context, *urn.SessionSubject, error) {
	if s.workloadGrant == nil || s.directWorkloads == nil || s.directIssuers == nil || c == nil || !time.Now().Before(c.expiresAt) || tenancy.ProjectID == uuid.Nil {
		return ctx, nil, errCredentialRejected
	}
	digest := sha256.Sum256([]byte(raw))
	cached, hit := s.directWorkloads.Get(digest)
	if hit && (cached.tenancy != tenancy || cached.audience != audience) {
		return ctx, nil, errCredentialRejected
	}
	presented := cached.presented
	if !hit {
		var err error
		presented, err = s.verifyDirect(ctx, tenancy, audience, raw)
		if err != nil {
			return ctx, nil, fmt.Errorf("verify direct JWT: %w", err)
		}
	}
	project := uuid.NullUUID{UUID: tenancy.ProjectID, Valid: true}
	issuer, err := workloadidentity.ResolveIssuerByURL(ctx, s.db, workloadidentity.ResolveIssuerParams{OrganizationID: tenancy.OrganizationID, ProjectID: project, IssuerURL: presented.issuerURL})
	if err != nil && !errors.Is(err, workloadidentity.ErrIssuerNotFound) {
		return ctx, nil, fmt.Errorf("%w: %w", errWorkloadSessionAdmissionLoad, err)
	}
	if err != nil || issuer.KeySource.Valid || issuer.ID != presented.issuerID || !issuer.AllowAssertionReuse.Valid || !issuer.AllowAssertionReuse.Bool {
		return ctx, nil, errCredentialRejected
	}
	if hit && issuer.JwksUri != presented.jwksURI {
		s.directWorkloads.Remove(digest)
		hit = false
		presented, err = s.verifyDirect(ctx, tenancy, audience, raw)
		if err != nil {
			return ctx, nil, fmt.Errorf("reverify direct JWT: %w", err)
		}
	}
	if !workloadAssertionPolicyMatches(issuer, presented) {
		return ctx, nil, errCredentialRejected
	}
	admitted, err := workloadidentity.IsExactlyAdmitted(ctx, s.db, workloadidentity.AdmissionParams{OrganizationID: tenancy.OrganizationID, ProjectID: project, WorkloadIssuerID: issuer.ID, Subject: presented.subject})
	if err != nil {
		return ctx, nil, fmt.Errorf("%w: %w", errWorkloadSessionAdmissionLoad, err)
	}
	if !admitted || !time.Now().Before(c.expiresAt) {
		return ctx, nil, errCredentialRejected
	}
	subject := urn.NewWorkloadSubject(issuer.ID, presented.subject)
	if _, _, err := subject.Workload(); err != nil {
		return ctx, nil, errCredentialRejected
	}
	if !hit {
		s.directWorkloads.Add(digest, verifiedDirectWorkload{tenancy: tenancy, audience: audience, presented: presented})
	}
	authCtx, err := s.sessionAuthContext(ctx, tenancy.OrganizationID, &tenancy.ProjectID, fmt.Sprintf("direct-workload:%x", digest))
	if err != nil {
		return ctx, nil, fmt.Errorf("direct workload context: %w", err)
	}
	if c.actorUID != "" {
		ctx = contextvalues.WithWorkloadActorUID(ctx, c.actorUID)
	}
	ctx = contextvalues.WithAuthenticatedActor(ctx, authCtx, urn.NewWorkloadPrincipal(issuer.ID, presented.subject))
	ctx, err = s.admitWorkloadSession(ctx, tenancy.OrganizationID, subject, credential)
	if err != nil {
		return ctx, nil, fmt.Errorf("direct workload admission: %w", err)
	}
	// An actor name can be reused after deletion. Check the signed incarnation
	// against live Kit ownership on every admission, including cached JWTs.
	if c.actorUID != "" {
		rows, err := tokenrepo.New(s.db).ListKitWorkloadBindings(ctx, tokenrepo.ListKitWorkloadBindingsParams{
			ProjectID: tenancy.ProjectID, OrganizationID: tenancy.OrganizationID,
			IssuerID: issuer.ID.String(), Subject: presented.subject, ActorUid: c.actorUID,
		})
		if err != nil {
			return ctx, nil, fmt.Errorf("%w: read Kit actor binding: %w", errWorkloadSessionAdmissionLoad, err)
		}
		// Non-Kit actors have no corresponding runtime.
		if len(rows) > 1 || (len(rows) == 1 && !rows[0].Active) {
			return ctx, nil, errCredentialRejected
		}
	}
	return ctx, &subject, nil
}

func (s *Service) directGateway(ctx context.Context, raw, audience string, c *directClaims, endpoint *ResolvedMcpEndpoint) (context.Context, *urn.SessionSubject, error) {
	gateway, err := gatewayTargetFromEndpoint(endpoint)
	if err != nil || gateway.kind != gatewayKindProject {
		return ctx, nil, errCredentialRejected
	}
	target, ok := gateway.authorizationTarget(endpoint.ProjectID)
	if !ok {
		return ctx, nil, errCredentialRejected
	}
	version := runtimepolicy.IssuedDelegatedPolicyVersion
	grants, err := encodeAgentSessionPolicy(*target, version)
	if err != nil {
		return ctx, nil, fmt.Errorf("direct gateway policy: %w", err)
	}
	ctx, subject, err := s.authenticateDirectWorkload(ctx, raw, audience, c, endpoint.workloadTenancy(), workloadSessionCredential{DerivesPolicyAtAdmission: false, DelegatedGrants: grants, DelegatedGrantsVersion: int32(version)})
	if err != nil {
		return ctx, nil, fmt.Errorf("direct gateway: %w", err)
	}
	agentID, ok := authz.AdmittedWorkloadAgent(ctx)
	if !ok {
		return ctx, nil, errCredentialRejected
	}
	ctx, ok = s.identityValidator.StampDirectWorkload(ctx, agentID, c.expiresAt)
	if !ok {
		return ctx, nil, errCredentialRejected
	}
	// Gateway entry checks this ceiling; each member checks live mcp:connect.
	return withWorkloadSessionReach(ctx, workloadSessionReachResource), subject, nil
}

func (s *Service) directInference(ctx context.Context, raw, audience, prefix string) (context.Context, bool, error) {
	denied := func() (context.Context, bool, error) { return ctx, true, oops.C(oops.CodeUnauthorized) }
	projectID, err := uuid.Parse(strings.TrimPrefix(audience, prefix))
	if err != nil || projectID == uuid.Nil || audience != prefix+projectID.String() {
		return denied()
	}
	c := directWorkloadClaims(raw, audience)
	if c == nil || !time.Now().Before(c.expiresAt) || s.workloadGrant == nil || s.directIssuers == nil {
		return denied()
	}
	// A previously verified presentation already binds the project and
	// organization. Only cold lookups spend the untrusted caller's budget.
	// The live project and issuer checks below still run for every request.
	var cached verifiedDirectWorkload
	var hit bool
	if s.directWorkloads != nil {
		cached, hit = s.directWorkloads.Get(sha256.Sum256([]byte(raw)))
	}
	if hit {
		if cached.audience != audience || cached.tenancy.ProjectID != projectID {
			return denied()
		}
	} else {
		caller, _ := ratelimit.ByCallerIP(ctx)
		if err := s.directIssuers.chargeScope(ctx, "inference-routing:"+caller); err != nil {
			return ctx, true, directAdmissionError(issuerAdmissionRefusal(err))
		}
	}
	project, err := projectsrepo.New(s.db).GetProjectByID(ctx, projectID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return ctx, true, fmt.Errorf("load direct inference project: %w", err)
	}
	if err != nil || (hit && cached.tenancy.OrganizationID != project.OrganizationID) {
		return denied()
	}
	version := runtimepolicy.InferenceIssuedPolicyVersion
	grants, err := encodeInferenceWorkloadPolicy(projectID, version)
	if err != nil {
		return ctx, true, fmt.Errorf("direct inference policy: %w", err)
	}
	// Direct inference has no OAuth authorization server. Scope its issuer
	// lookup and replay budgets to the signed project instead.
	tenancy := workloadTenancy{OrganizationID: project.OrganizationID, ProjectID: projectID, UserSessionIssuerID: projectID}
	authorized, _, err := s.authenticateDirectWorkload(ctx, raw, audience, c, tenancy, workloadSessionCredential{DerivesPolicyAtAdmission: false, DelegatedGrants: grants, DelegatedGrantsVersion: int32(version)})
	if errors.Is(err, errOrganizationDisabled) {
		return ctx, true, oops.E(oops.CodeForbidden, err, "this organization is disabled, please reach out to support@speakeasy.com for more information")
	}
	if errors.Is(err, errCredentialRejected) {
		return denied()
	}
	if err != nil {
		return ctx, true, fmt.Errorf("authenticate direct inference: %w", err)
	}
	authCtx, ok := contextvalues.GetAuthContext(authorized)
	if !ok || authCtx == nil {
		return denied()
	}
	authCtx.ProjectSlug = &project.Slug
	if err := s.authz.Require(authorized, authz.InferenceExecuteCheck(projectID.String())); err != nil {
		return ctx, true, fmt.Errorf("direct inference authorization: %w", err)
	}
	return authorized, true, nil
}
