package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type agentSessionCredential struct {
	AuthorizerUserID       string
	DelegatedGrants        []byte
	DelegatedGrantsVersion int32
}

func encodeAgentSessionPolicy(target AgentAuthorizationTarget, version runtimepolicy.DelegatedPolicyVersion) ([]byte, error) {
	if target.Scope != authz.ScopeMCPConnect {
		return nil, fmt.Errorf("agent session target has unsupported scope %q", target.Scope)
	}
	policy, err := runtimepolicy.NewDelegatedPolicy(version, []authz.Grant{{
		PrincipalUrn: "",
		Scope:        target.Scope,
		Selector: authz.Selector{
			authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
			authz.SelectorKeyResourceID:   target.MCPResourceID.String(),
			authz.SelectorKeyProjectID:    target.ProjectID.String(),
		},
		Inferred: false,
	}})
	if err != nil {
		return nil, fmt.Errorf("construct agent session policy: %w", err)
	}
	encoded, err := runtimepolicy.EncodeDelegatedPolicy(version, policy)
	if err != nil {
		return nil, fmt.Errorf("encode agent session policy: %w", err)
	}
	return encoded, nil
}

func newAgentSessionCredential(target AgentAuthorizationTarget, authorizerUserID string) (agentSessionCredential, error) {
	version := runtimepolicy.IssuedDelegatedPolicyVersion
	encoded, err := encodeAgentSessionPolicy(target, version)
	if err != nil {
		return agentSessionCredential{}, err
	}
	if authorizerUserID == "" {
		return agentSessionCredential{}, fmt.Errorf("agent session authorizer is missing")
	}
	return agentSessionCredential{
		AuthorizerUserID:       authorizerUserID,
		DelegatedGrants:        encoded,
		DelegatedGrantsVersion: int32(version),
	}, nil
}

// agentCredentialRejected marks a stored agent credential that cannot be honoured, not a setup fault.
func agentCredentialRejected() error {
	return oops.E(oops.CodeUnauthorized, errCredentialRejected, "%s", oops.CodeUnauthorized.UserMessage())
}

func loadAgentSessionCredential(
	endpoint *ResolvedMcpEndpoint,
	subject urn.SessionSubject,
	storedSubject urn.SessionSubject,
	organizationID pgtype.Text,
	authorizerUserID pgtype.Text,
	delegatedGrants []byte,
	delegatedGrantsVersion pgtype.Int4,
) (agentSessionCredential, error) {
	if subject.Kind != urn.SessionSubjectKindAgent {
		return agentSessionCredential{}, oops.C(oops.CodeUnauthorized)
	}
	if subject.String() != storedSubject.String() ||
		!organizationID.Valid || organizationID.String != endpoint.OrganizationID ||
		!authorizerUserID.Valid || authorizerUserID.String == "" || delegatedGrants == nil || !delegatedGrantsVersion.Valid {
		return agentSessionCredential{}, agentCredentialRejected()
	}
	if _, err := uuid.Parse(subject.ID); err != nil {
		return agentSessionCredential{}, agentCredentialRejected()
	}

	version := runtimepolicy.DelegatedPolicyVersion(delegatedGrantsVersion.Int32)
	decoded, err := runtimepolicy.DecodeDelegatedPolicy(version, delegatedGrants)
	if err != nil {
		return agentSessionCredential{}, agentCredentialRejected()
	}
	normalized, err := runtimepolicy.EncodeDelegatedPolicy(version, decoded)
	if err != nil {
		return agentSessionCredential{}, agentCredentialRejected()
	}
	target, ok := agentAuthorizationTarget(endpoint)
	if !ok {
		return agentSessionCredential{}, oops.C(oops.CodeUnauthorized)
	}
	expected, err := encodeAgentSessionPolicy(*target, version)
	if err != nil {
		return agentSessionCredential{}, oops.C(oops.CodeUnauthorized)
	}
	if !bytes.Equal(normalized, expected) {
		return agentSessionCredential{}, agentCredentialRejected()
	}

	return agentSessionCredential{
		AuthorizerUserID:       authorizerUserID.String,
		DelegatedGrants:        append([]byte(nil), delegatedGrants...),
		DelegatedGrantsVersion: delegatedGrantsVersion.Int32,
	}, nil
}

func (s *Service) prepareAgentSessionContext(ctx context.Context, endpoint *ResolvedMcpEndpoint, subject urn.SessionSubject, credential agentSessionCredential) (context.Context, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || subject.Kind != urn.SessionSubjectKindAgent {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	actor := urn.NewPrincipal(urn.PrincipalTypeAgent, subject.ID)
	ctx = contextvalues.WithPrincipalCredentialAuthorization(ctx, authCtx, actor, contextvalues.PrincipalCredential{
		AuthorizerUserID:         credential.AuthorizerUserID,
		DelegatedGrants:          credential.DelegatedGrants,
		DelegatedGrantsVersion:   credential.DelegatedGrantsVersion,
		DerivesPolicyAtAdmission: false,
	})
	return ctx, nil
}

func (s *Service) admitAgentSession(ctx context.Context, endpoint *ResolvedMcpEndpoint, subject urn.SessionSubject, credential agentSessionCredential) (context.Context, error) {
	ctx, err := s.prepareAgentSessionContext(ctx, endpoint, subject, credential)
	if err != nil {
		return ctx, err
	}
	ctx, err = s.authz.PrepareContext(ctx)
	if err != nil {
		return ctx, fmt.Errorf("prepare agent session authorization: %w", err)
	}
	return s.requireAgentSessionAuthorization(ctx, endpoint)
}

func (s *Service) requireAgentSessionAuthorization(ctx context.Context, endpoint *ResolvedMcpEndpoint) (context.Context, error) {
	if endpoint.isGateway() {
		// Gateway entry and member authorization are separate decisions.
		return ctx, nil
	}
	target, ok := agentAuthorizationTarget(endpoint)
	if !ok {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	connect := target.connectCheck()
	if err := s.authz.Require(ctx, connect); err != nil {
		if denied, ok := errors.AsType[*authz.DeniedError](err); ok && denied.OwnerRefused {
			err = fmt.Errorf("%w: %w", errAgentOwnerCannotConnect, err)
		}
		return ctx, err
	}
	return ctx, nil
}
