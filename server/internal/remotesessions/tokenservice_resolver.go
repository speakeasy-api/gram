package remotesessions

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// remoteSessionCallerPrincipal identifies the caller, not the user who owns
// its credential. API keys use the authenticated actor, never the key creator
// or authorizer. Agent session callers also carry an explicit agent subject.
func remoteSessionCallerPrincipal(ctx context.Context, subject urn.SessionSubject) (uuid.UUID, bool, error) {
	actor, authenticated := contextvalues.AuthenticatedActor(ctx)
	if authenticated && actor.Type == urn.PrincipalTypeWorkload && subject.Kind == urn.SessionSubjectKindAgent {
		agentID, _, ok := workloadActsAsAgent(ctx, subject)
		if !ok {
			return uuid.Nil, true, ErrInvalidAuthorizationRequest
		}
		return agentID, true, nil
	}
	if authenticated && actor.Type == urn.PrincipalTypeAgent {
		id, err := uuid.Parse(actor.ID)
		if err != nil || id == uuid.Nil {
			return uuid.Nil, true, ErrInvalidAuthorizationRequest
		}
		if subject.Kind == urn.SessionSubjectKindAgent && subject.ID != actor.ID {
			return uuid.Nil, true, ErrInvalidAuthorizationRequest
		}
		return id, true, nil
	}
	if subject.Kind == urn.SessionSubjectKindAgent {
		if authenticated {
			return uuid.Nil, true, ErrInvalidAuthorizationRequest
		}
		id, err := uuid.Parse(subject.ID)
		if err != nil || id == uuid.Nil {
			return uuid.Nil, true, ErrInvalidAuthorizationRequest
		}
		return id, true, nil
	}
	return uuid.Nil, false, nil
}

// workloadAgentAttachmentKey carries the authorization a workload in ctx was
// given to be served by a connection attached to its agent.
type workloadAgentAttachmentKey struct{}

// workloadAgentAttachment is that authorization: the agent, and once the
// caller's auth client check has permitted one, the exact attached
// connection.
type workloadAgentAttachment struct {
	agentID       uuid.UUID
	remoteSession uuid.UUID
}

// WithWorkloadAgentAttachments lets a workload served as agentID look up which
// connection is attached to that agent, so its auth client check can be
// decided for the connection's owner. It reads no token: only
// WithWorkloadAgentAttachment releases one. A workload without it is served
// by its owner's own connection, never by an attachment.
func WithWorkloadAgentAttachments(ctx context.Context, agentID uuid.UUID) context.Context {
	return context.WithValue(ctx, workloadAgentAttachmentKey{}, workloadAgentAttachment{agentID: agentID, remoteSession: uuid.Nil})
}

// WithWorkloadAgentAttachment authorizes a workload served as agentID to read
// the one connection attached to that agent that its auth client check
// permitted, remoteSessionID. Token resolution and reconnect checks serve no
// other connection.
func WithWorkloadAgentAttachment(ctx context.Context, agentID, remoteSessionID uuid.UUID) context.Context {
	return context.WithValue(ctx, workloadAgentAttachmentKey{}, workloadAgentAttachment{agentID: agentID, remoteSession: remoteSessionID})
}

// workloadActsAsAgent reports the agent a workload in ctx is served as, and
// the attached connection it was permitted, uuid.Nil before its check. It
// holds only when the caller authorized the workload for its agent's
// attachments, subject names exactly that agent, and that agent is the one
// live workload admission assigned it. Any other workload, including one on a
// path that never checked an attachment, keeps its owner's path, and a
// subject naming another agent is not the workload's to use.
func workloadActsAsAgent(ctx context.Context, subject urn.SessionSubject) (uuid.UUID, uuid.UUID, bool) {
	actor, ok := contextvalues.AuthenticatedActor(ctx)
	if !ok || actor.Type != urn.PrincipalTypeWorkload || subject.Kind != urn.SessionSubjectKindAgent {
		return uuid.Nil, uuid.Nil, false
	}
	scope, scoped := ctx.Value(workloadAgentAttachmentKey{}).(workloadAgentAttachment)
	agentID, admitted := authz.AdmittedWorkloadAgent(ctx)
	if !scoped || !admitted || scope.agentID != agentID || agentID.String() != subject.ID {
		return uuid.Nil, uuid.Nil, false
	}
	return agentID, scope.remoteSession, true
}

// workloadAgentStillAdmitted reports whether live admission still assigns the
// workload in ctx agentID, owned by the owner admitted when the request
// began. A blocking refresh can outlast a change to the assignment, so the
// context's admission is not enough to release a token after one. It asks
// nothing of the owner beyond admission: the attachment's use was decided by
// the auth client check, as it is for an agent key, and readiness and token
// release must agree.
func (m *ChallengeManager) workloadAgentStillAdmitted(ctx context.Context, organizationID string, agentID uuid.UUID) (bool, error) {
	auth, ok := contextvalues.GetAuthContext(ctx)
	owner, hasOwner := authz.AdmittedWorkloadOwner(ctx)
	if !ok || auth == nil || !hasOwner || organizationID == "" || auth.ActiveOrganizationID != organizationID {
		return false, nil
	}
	admission, err := runtimepolicy.AdmitWorkloadSession(ctx, m.db)
	if err != nil {
		// Admission refuses with one unauthorized error whatever changed.
		if refused, ok := errors.AsType[*oops.ShareableError](err); ok && refused.Code == oops.CodeUnauthorized {
			return false, nil
		}
		return false, fmt.Errorf("readmit workload served as its agent: %w", err)
	}
	return admission.AgentPrincipal == urn.NewPrincipal(urn.PrincipalTypeAgent, agentID.String()).String() && admission.OwnerUserID == owner, nil
}

// principalAPIKeyAuthorizer reports the validated authorizer of an admitted
// agent principal (a principal-backed API key or an agent session) when
// caller is exactly that user's subject, the owner the auth client check
// named. Any other caller keeps the agent's own principal.
func principalAPIKeyAuthorizer(ctx context.Context, caller urn.SessionSubject) (string, bool) {
	actor, ok := contextvalues.AuthenticatedActor(ctx)
	if !ok || actor.Type != urn.PrincipalTypeAgent || caller.Kind != urn.SessionSubjectKindUser {
		return "", false
	}
	credential, ok := contextvalues.PrincipalCredentialAuthorization(ctx)
	if !ok || credential.AuthorizerUserID == "" || credential.AuthorizerUserID != caller.ID {
		return "", false
	}
	return credential.AuthorizerUserID, true
}

// resolveCallerUpstreamToken separates admission identity from credential
// source. Only scoped callers can use attachments; a missing or revoked
// attachment never falls back to the agent's or owner's grant, and a revoked
// attachment never serves. An admitted agent principal reads its authorizer's
// own connection only when the caller asks for exactly that user, after the
// auth client check decided the agent's own mcp:auth for that owner.
func (m *ChallengeManager) resolveCallerUpstreamToken(ctx context.Context, attribution RefreshAttribution, lookup tokenLookup, projectID uuid.UUID, organizationID string, userSessionIssuerID, clientID uuid.UUID, caller urn.SessionSubject, resource string) (resolvedUpstreamToken, error) {
	var zero resolvedUpstreamToken
	// A workload served as its agent reads only the agent's attachments below,
	// never its owner's or an authorizer's connection.
	workloadAgent, permitted, asAgent := workloadActsAsAgent(ctx, caller)
	if actor, ok := contextvalues.AuthenticatedActor(ctx); ok && actor.Type == urn.PrincipalTypeWorkload && !asAgent {
		return m.resolveWorkloadUpstreamToken(ctx, attribution, lookup, projectID, organizationID, userSessionIssuerID, clientID, caller, resource)
	}
	// A subject alone is not authority to select a workload owner's grant.
	if caller.Kind == urn.SessionSubjectKindWorkload {
		return zero, ErrInvalidAuthorizationRequest
	}
	if credential, ok := principalcredential.FromContext(ctx); ok && !asAgent {
		return m.resolveAuthorizerUpstreamToken(ctx, attribution, lookup, projectID, organizationID, userSessionIssuerID, clientID, resource, credential.Credential.AuthorizerUserID)
	}
	// The auth client check already decided the agent's own mcp:auth against
	// the authorizer as the connection's owner, for a typed client or a
	// handback to the outbound client choice; the key then reads exactly that
	// user's connection, never an attachment or the agent's own.
	if authorizer, ok := principalAPIKeyAuthorizer(ctx, caller); ok {
		return m.resolveAuthorizerUpstreamToken(ctx, attribution, lookup, projectID, organizationID, userSessionIssuerID, clientID, resource, authorizer)
	}
	principalID, attached, err := remoteSessionCallerPrincipal(ctx, caller)
	if err != nil {
		return zero, err
	}
	if !attached && lookup == lookupAuthClient {
		return m.resolveTenantUpstreamToken(ctx, attribution, projectID, organizationID, clientID, caller, resource)
	}
	if !attached {
		return m.resolveUpstreamToken(ctx, attribution, clientID, caller, resource)
	}
	if projectID == uuid.Nil || organizationID == "" || userSessionIssuerID == uuid.Nil || clientID == uuid.Nil {
		return zero, ErrInvalidAuthorizationRequest
	}
	// A workload is served only the attachment its auth client check
	// permitted, never one it was merely allowed to look up.
	if asAgent && permitted == uuid.Nil {
		return zero, nil
	}
	q := remotesessions_repo.New(m.db)
	params := remotesessions_repo.GetPrincipalRemoteSessionBindingParams{
		ProjectID:             projectID,
		OrganizationID:        organizationID,
		PrincipalID:           principalID,
		UserSessionIssuerID:   userSessionIssuerID,
		RemoteSessionClientID: clientID,
	}
	source, err := q.GetPrincipalRemoteSessionBinding(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, nil
	}
	if err != nil {
		return zero, fmt.Errorf("get principal outbound session binding: %w", err)
	}
	if source.SubjectUrn.Kind != urn.SessionSubjectKindUser || (asAgent && source.ID != permitted) {
		return zero, nil
	}
	resolved, err := m.resolveCredentialToken(ctx, attribution, source, resource)
	if err != nil || resolved.Token == "" {
		return resolved, err
	}
	// Refresh can block on an upstream request. Recheck attachment authorization
	// before releasing the token, without adopting a changed credential source.
	current, err := q.GetPrincipalRemoteSessionBinding(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, nil
	}
	if err != nil {
		return zero, fmt.Errorf("recheck principal outbound session binding: %w", err)
	}
	if current.ID != source.ID || current.GrantGeneration != source.GrantGeneration {
		return zero, nil
	}
	if asAgent {
		// The workload's assignment can change while the refresh blocks,
		// independently of the attachment.
		admitted, err := m.workloadAgentStillAdmitted(ctx, organizationID, workloadAgent)
		if err != nil {
			return zero, err
		}
		if !admitted {
			return zero, nil
		}
	}
	return resolved, nil
}

// resolveTenantUpstreamToken is resolveUpstreamToken for the auth client
// resolver: a plain caller's own session, only when its consent came through
// the server's organization.
func (m *ChallengeManager) resolveTenantUpstreamToken(ctx context.Context, attribution RefreshAttribution, projectID uuid.UUID, organizationID string, clientID uuid.UUID, caller urn.SessionSubject, resource string) (resolvedUpstreamToken, error) {
	var zero resolvedUpstreamToken
	q := remotesessions_repo.New(m.db)
	sess, err := activeUserRemoteSession(ctx, q, lookupAuthClient, caller, clientID, projectID, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return zero, nil
	case err != nil:
		return zero, err
	}
	resolved, err := m.resolveCredentialToken(ctx, attribution, sess, resource)
	if err != nil || resolved.Token == "" {
		return resolved, err
	}
	// Recheck after a possibly blocking refresh, without adopting a reconnected grant.
	current, err := activeUserRemoteSession(ctx, q, lookupAuthClient, caller, clientID, projectID, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return zero, nil
	case err != nil:
		return zero, fmt.Errorf("recheck caller credential: %w", err)
	}
	if current.ID != sess.ID || current.GrantGeneration != sess.GrantGeneration {
		return zero, nil
	}
	return resolved, nil
}

// resolveAuthorizerUpstreamToken serves a request made with a principal
// credential from the upstream session of the user the credential acts for,
// on the fly: the session is the user's own, never bound to the credential's
// principal. A credential with no authorizing user has no session to use.
// This path never falls back to an owner or the principal's own sessions.
func (m *ChallengeManager) resolveAuthorizerUpstreamToken(ctx context.Context, attribution RefreshAttribution, lookup tokenLookup, projectID uuid.UUID, organizationID string, userSessionIssuerID, clientID uuid.UUID, resource, authorizerUserID string) (resolvedUpstreamToken, error) {
	var zero resolvedUpstreamToken
	if authorizerUserID == "" {
		return zero, nil
	}
	q := remotesessions_repo.New(m.db)
	authorizer := urn.NewUserSubject(authorizerUserID)
	selected, err := tenantUserRemoteSession(ctx, q, lookup, authorizer, clientID, projectID, organizationID, userSessionIssuerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, nil
	}
	if err != nil {
		return zero, fmt.Errorf("select authorizing user credential: %w", err)
	}
	resolved, err := m.resolveCredentialToken(ctx, attribution, selected, resource)
	if err != nil || resolved.Token == "" {
		return resolved, err
	}
	// Recheck after a possibly blocking refresh, without adopting a reconnected grant.
	current, err := tenantUserRemoteSession(ctx, q, lookup, authorizer, clientID, projectID, organizationID, userSessionIssuerID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return zero, nil
	case err != nil:
		return zero, fmt.Errorf("recheck authorizing user credential: %w", err)
	}
	if current.ID != selected.ID || current.GrantGeneration != selected.GrantGeneration {
		return zero, nil
	}
	return resolved, nil
}

// workloadCredentialOwner resolves live assignment and owner eligibility using
// the same admission snapshot as workload authorization. Provenance cached on
// the context is not sufficient after a blocking outbound refresh.
func (m *ChallengeManager) workloadCredentialOwner(ctx context.Context, projectID uuid.UUID, organizationID string, caller urn.SessionSubject) (authz.WorkloadSessionAdmission, error) {
	var zero authz.WorkloadSessionAdmission
	auth, ok := contextvalues.GetAuthContext(ctx)
	actor, authenticated := contextvalues.AuthenticatedActor(ctx)
	if !ok || auth == nil || !authenticated || actor.Type != urn.PrincipalTypeWorkload ||
		caller.Kind != urn.SessionSubjectKindWorkload || caller.ID != actor.ID ||
		organizationID == "" || projectID == uuid.Nil || auth.ActiveOrganizationID != organizationID ||
		(auth.ProjectID != nil && *auth.ProjectID != projectID) {
		return zero, ErrInvalidAuthorizationRequest
	}
	admission, err := runtimepolicy.AdmitWorkloadSession(ctx, m.db)
	if err != nil {
		return zero, fmt.Errorf("admit workload credential owner: %w", err)
	}
	allowed, err := authz.GrantsAuthorize(admission.Owner, authz.Project(authz.ProjectIDOf(projectID)).Read())
	if err != nil {
		return zero, fmt.Errorf("authorize workload owner project access: %w", err)
	}
	if !allowed {
		return zero, ErrNoValidToken
	}
	return admission, nil
}

func (m *ChallengeManager) resolveWorkloadUpstreamToken(ctx context.Context, attribution RefreshAttribution, lookup tokenLookup, projectID uuid.UUID, organizationID string, userSessionIssuerID, clientID uuid.UUID, caller urn.SessionSubject, resource string) (resolvedUpstreamToken, error) {
	var zero resolvedUpstreamToken
	admission, err := m.workloadCredentialOwner(ctx, projectID, organizationID, caller)
	if err != nil {
		return zero, err
	}
	q := remotesessions_repo.New(m.db)
	owner := urn.NewUserSubject(admission.OwnerUserID)
	selected, err := tenantUserRemoteSession(ctx, q, lookup, owner, clientID, projectID, organizationID, userSessionIssuerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, nil
	}
	if err != nil {
		return zero, fmt.Errorf("select workload owner credential: %w", err)
	}
	resolved, err := m.resolveCredentialToken(ctx, attribution, selected, resource)
	if err != nil || resolved.Token == "" {
		return resolved, err
	}
	current, err := m.workloadCredentialOwner(ctx, projectID, organizationID, caller)
	if err != nil {
		return zero, err
	}
	if current.AgentPrincipal != admission.AgentPrincipal || current.OwnerUserID != admission.OwnerUserID {
		return zero, nil
	}
	// Recheck the tenant binding, membership and grant after refresh, without
	// adopting a replacement session or a reconnected grant.
	session, err := tenantUserRemoteSession(ctx, q, lookup, owner, clientID, projectID, organizationID, userSessionIssuerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, nil
	}
	if err != nil {
		return zero, fmt.Errorf("recheck workload owner credential: %w", err)
	}
	if session.ID != selected.ID || session.GrantGeneration != selected.GrantGeneration {
		return zero, nil
	}
	return resolved, nil
}
