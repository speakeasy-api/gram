package orgencryption

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// UseCase names one consumer of organization encryption. Each use case gets
// its own DEK per organization, so rotating or compromising one consumer's key
// leaves the others alone.
type UseCase string

const (
	// UseCaseTailscaleGatewayState is the use case for Tailscale gateway state.
	UseCaseTailscaleGatewayState UseCase = "tailscale-gateway-state"

	// UseCaseOAuthClientSecrets is the use case for the client secrets of
	// outbound session clients, the OAuth clients Speakeasy uses for outbound
	// sign-in, and for the static header values of their authorization
	// servers. Every organization is in org_kms for it: see AlwaysOrgKMS.
	// Global clients, which belong to no organization, keep their secret
	// under the platform key outside this use case.
	UseCaseOAuthClientSecrets UseCase = "oauth-client-secrets" //nolint:gosec // G101: a use case name, not a credential

	// UseCaseOAuthSessionTokens is the use case for the outbound OAuth tokens
	// and related values Speakeasy stores for remote sessions, trusted issuer
	// sessions and EMA credentials. Every organization is in org_kms for it:
	// see AlwaysOrgKMS.
	UseCaseOAuthSessionTokens UseCase = "oauth-session-tokens" //nolint:gosec // G101: a use case name, not a credential

	// UseCaseChatTranscripts isolates transcript payloads from other consumers.
	// Storage integration is not yet enabled, so platform-key transitions are
	// deliberately unavailable for this use case.
	UseCaseChatTranscripts UseCase = "chat-transcripts"

	// UseCaseAIProviderKeys is the use case for customer model provider keys
	// and provisioned OpenRouter keys.
	UseCaseAIProviderKeys UseCase = "ai-provider-keys"

	// UseCaseAIIntegrationKeys is the use case for AI integration API keys and
	// Anthropic inference webhook signing secrets. Every organization is in
	// org_kms for it: see AlwaysOrgKMS.
	UseCaseAIIntegrationKeys UseCase = "ai-integration-keys"

	// UseCaseMarketplaceTokens is the use case for the plugin marketplace
	// tokens, the URL-as-secret credentials of marketplace install URLs.
	UseCaseMarketplaceTokens UseCase = "marketplace-tokens"

	// UseCaseFunctionRunnerKeys is the use case for the per-function keys
	// Speakeasy Functions runners and the server authenticate each other with.
	UseCaseFunctionRunnerKeys UseCase = "function-runner-keys"

	// UseCaseTailscaleOAuthClients is the use case for the Tailscale OAuth
	// clients organizations connect their private network ingress with. Every
	// organization is in org_kms for it: see AlwaysOrgKMS.
	UseCaseTailscaleOAuthClients UseCase = "tailscale-oauth-clients"

	// UseCaseSlackWorkspaceTokens is the use case for the OAuth token bundles
	// of the Slack workspaces organizations connect to their directory.
	UseCaseSlackWorkspaceTokens UseCase = "slack-workspace-tokens"

	// UseCaseDeviceIntegrationCredentials is the use case for the MDM and GRC
	// provider credentials organizations save for device integrations.
	UseCaseDeviceIntegrationCredentials UseCase = "device-integration-credentials"

	// UseCaseChannelsMessages is the use case for Channels message bodies.
	// Messages written before it existed are plaintext, not platform-key
	// ciphertexts, so it has no transitions: new bodies are sealed only under
	// organization keys.
	UseCaseChannelsMessages UseCase = "channels-messages"
)

// registeredUseCases lists every use case the package accepts. Add a consumer
// here before calling any entry point with its name.
var registeredUseCases = []UseCase{
	UseCaseTailscaleGatewayState,
	UseCaseOAuthClientSecrets,
	UseCaseOAuthSessionTokens,
	UseCaseChatTranscripts,
	UseCaseAIProviderKeys,
	UseCaseAIIntegrationKeys,
	UseCaseMarketplaceTokens,
	UseCaseFunctionRunnerKeys,
	UseCaseTailscaleOAuthClients,
	UseCaseSlackWorkspaceTokens,
	UseCaseDeviceIntegrationCredentials,
	UseCaseChannelsMessages,
}

// ParseUseCase returns the registered use case named value.
func ParseUseCase(value string) (UseCase, error) {
	useCase := UseCase(value)
	if err := useCase.validate(); err != nil {
		return "", err
	}

	return useCase, nil
}

func (u UseCase) validate() error {
	if !slices.Contains(registeredUseCases, u) {
		return fmt.Errorf("%w: %q", ErrUnknownUseCase, string(u))
	}

	return nil
}

// AlwaysOrgKMS reports whether every organization is in org_kms for the use
// case, with or without a transition row, and no transition can change that.
// Its values are written and read only under organization keys. Values it
// held under the platform key stay in their columns, unread and unchanged:
// nothing clears them, and writers keep them when they store a new
// organization-key copy. A value held only under the platform key reads as
// unreadable until it is stored again.
func (u UseCase) AlwaysOrgKMS() bool {
	switch u {
	case UseCaseAIIntegrationKeys, UseCaseOAuthClientSecrets, UseCaseOAuthSessionTokens, UseCaseTailscaleOAuthClients:
		return true
	default:
		return false
	}
}

// validateTransition refuses to report or change migration state for a use
// case whose existing values are plaintext, not platform-key ciphertexts that
// Cipher can open: chat transcripts and Channels message bodies.
func (u UseCase) validateTransition() error {
	if err := u.validate(); err != nil {
		return err
	}
	if u == UseCaseChatTranscripts {
		return fmt.Errorf("%w: chat transcript storage migration is not available", ErrTransitionNotAllowed)
	}
	if u == UseCaseChannelsMessages {
		return fmt.Errorf("%w: channels message storage migration is not available", ErrTransitionNotAllowed)
	}

	return nil
}

// associatedDataSeparator joins associated data fields. NUL cannot appear in
// an organization id, a registered use case or a column name.
const associatedDataSeparator = "\x00"

// valueAssociatedData is the associated data a value is sealed with. It binds
// the organization, the use case and the table column the ciphertext is
// stored in.
func valueAssociatedData(organizationID string, useCase UseCase, column string) []byte {
	return []byte(strings.Join([]string{"orgencryption/value/v1", organizationID, string(useCase), column}, associatedDataSeparator))
}

// wrapAssociatedData is the associated data a DEK is wrapped with in KMS. It
// does not name the KEK, so a switch re-wraps under the same associated data.
func wrapAssociatedData(organizationID string, dataKeyID uuid.UUID, useCase string) []byte {
	return []byte(strings.Join([]string{"orgencryption/dek/v1", organizationID, dataKeyID.String(), useCase}, associatedDataSeparator))
}
