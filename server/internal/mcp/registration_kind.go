package mcp

import (
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
)

// registrationKindOf classifies the client behind an OAuth flow from its
// client_id alone, so every flow stage can tag it without loading the client
// row. A CIMD row's client_id must equal its metadata document URL, and
// Speakeasy mints every other client_id itself, so the shape is decisive for
// CIMD. Operator-created clients share the DCR shape and storage, so they are
// counted as DCR.
//
// The dashboard Inspect client is first party here, while
// mcpconnectionattempts.AppOf files it under the dcr app. The split is
// deliberate: these metrics ask which flows depend on dynamic registration,
// and the Inspect client is provisioned by Speakeasy rather than registered
// through /register, whereas connection health groups apps by how their
// client_id looks.
func registrationKindOf(clientID string) mcpmetrics.RegistrationKind {
	switch {
	case clientID == "", clientID == dashboardInspectClientID:
		return mcpmetrics.RegistrationKindFirstParty
	case cimd.IsClientIDURL(clientID):
		return mcpmetrics.RegistrationKindCIMD
	default:
		return mcpmetrics.RegistrationKindDCR
	}
}

// oauthFlowFor builds the oauth.flow.* dimensions of a flow.
func oauthFlowFor(issuerID, mcpSlug, clientID string) mcpmetrics.OAuthFlow {
	return mcpmetrics.OAuthFlow{IssuerID: issuerID, MCPSlug: mcpSlug, RegistrationKind: registrationKindOf(clientID)}
}

// registrationKind is the kind of client the flow this challenge belongs to
// signs in. A first-party challenge is first party whatever client_id it
// carries.
func (s AuthnChallengeState) registrationKind() mcpmetrics.RegistrationKind {
	if s.FirstParty {
		return mcpmetrics.RegistrationKindFirstParty
	}
	return registrationKindOf(s.ClientID)
}

// oauthFlow builds the oauth.flow.* dimensions of the flow this challenge
// belongs to.
func (s AuthnChallengeState) oauthFlow(mcpSlug string) mcpmetrics.OAuthFlow {
	return mcpmetrics.OAuthFlow{IssuerID: s.UserSessionIssuerID.String(), MCPSlug: mcpSlug, RegistrationKind: s.registrationKind()}
}
