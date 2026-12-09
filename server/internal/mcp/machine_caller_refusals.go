package mcp

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/urn"
)

// servesPeopleOnlyReason is the detail and metric label of a people-only refusal.
const servesPeopleOnlyReason = "organization_gateway_people_only"

// errServesPeopleOnly marks a workload or agent refused by a gateway that serves people only.
var errServesPeopleOnly = errors.New("the organization gateway serves people only")

// servesPeopleOnly is the refusal's first sentence, true wherever it is given.
const servesPeopleOnly = "The organization gateway serves people only."

// servesPeopleOnlyDescription adds where workloads and agents are served instead; RFC 6750 allows
// no '"' or '\\', and a comma would split a naive WWW-Authenticate parser.
const servesPeopleOnlyDescription = servesPeopleOnly + " Use a project gateway or connect to the server directly."

// peopleOnlyError is a people-only refusal and the caller it verified, nil when none verified.
type peopleOnlyError struct {
	subject *urn.SessionSubject
}

func (e *peopleOnlyError) Error() string { return errServesPeopleOnly.Error() }
func (e *peopleOnlyError) Unwrap() error { return errServesPeopleOnly }

// principalCredentialPeopleOnlyRefusal verifies a principal credential once, for the row and the admission metric.
func (s *Service) principalCredentialPeopleOnlyRefusal(token, organizationID string) *peopleOnlyError {
	subject, err := s.principalCredentialSubject(token, organizationID)
	if err != nil {
		return &peopleOnlyError{subject: nil}
	}
	return &peopleOnlyError{subject: &subject}
}

// peopleOnlyCallerKind is the caller kind a people-only refusal in err verified; judged is false
// when err holds no such refusal, so the caller is still to be attributed.
func peopleOnlyCallerKind(err error) (kind gatewayCallerKind, ok, judged bool) {
	refusal, found := errors.AsType[*peopleOnlyError](err)
	if !found {
		return 0, false, false
	}
	if refusal.subject == nil {
		return 0, false, true
	}
	switch refusal.subject.Kind {
	case urn.SessionSubjectKindAgent:
		return gatewayCallerAgent, true, true
	case urn.SessionSubjectKindWorkload:
		return gatewayCallerWorkload, true, true
	default:
		return 0, false, true
	}
}

// principalCredentialSubject is the session subject of a principal credential whose signature
// verifies and that acts in organizationID.
func (s *Service) principalCredentialSubject(token, organizationID string) (urn.SessionSubject, error) {
	if s.principalCredentials == nil {
		return urn.SessionSubject{}, errors.New("principal credentials are not served")
	}
	authenticated, err := s.principalCredentials.Validate(token)
	if err != nil {
		return urn.SessionSubject{}, fmt.Errorf("validate principal credential: %w", err)
	}
	if authenticated.Credential.OrganizationID != organizationID {
		return urn.SessionSubject{}, errors.New("principal credential acts in another organization")
	}
	return principalSessionSubject(authenticated.Credential.Principal)
}

// principalSessionSubject is the session subject an agent or workload principal acts as.
func principalSessionSubject(principal urn.Principal) (urn.SessionSubject, error) {
	if principal.Type == urn.PrincipalTypeAgent {
		agentID, err := uuid.Parse(principal.ID)
		if err != nil {
			return urn.SessionSubject{}, fmt.Errorf("parse agent principal: %w", err)
		}
		return urn.NewAgentSubject(agentID), nil
	}
	issuerID, externalSubject, err := principal.Workload()
	if err != nil {
		return urn.SessionSubject{}, fmt.Errorf("parse workload principal: %w", err)
	}
	return urn.NewWorkloadSubject(issuerID, externalSubject), nil
}

// endpointNotAgentAddressableReason refuses a workload grant on an endpoint no workload session can be bound to.
const endpointNotAgentAddressableReason = "endpoint_not_agent_addressable"

// endpointNotAgentAddressableDescription names what such an endpoint lacks.
const endpointNotAgentAddressableDescription = "This server cannot take workload sign-ins. Its Speakeasy record lacks the organization, project, sign-in settings or ID a workload session is tied to."
