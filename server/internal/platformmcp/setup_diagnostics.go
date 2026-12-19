package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// SetupCategory is the privacy-safe reason an MCP setup needs attention. Values
// are server-authored from typed errors or closed evidence codes; raw provider,
// network, or protocol text must never be used as a category.
type SetupCategory string

const (
	SetupCategoryInvalidURL                     SetupCategory = "invalid_url"
	SetupCategoryUnsafeTargetOrRedirect         SetupCategory = "unsafe_target_or_redirect"
	SetupCategoryUnreachable                    SetupCategory = "unreachable"
	SetupCategoryTimeout                        SetupCategory = "timeout"
	SetupCategoryInvalidMCPResponse             SetupCategory = "invalid_mcp_response"
	SetupCategoryAuthenticationRequired         SetupCategory = "authentication_required"
	SetupCategoryConfigurationRequired          SetupCategory = "configuration_required"
	SetupCategoryOAuthMetadataIncomplete        SetupCategory = "oauth_metadata_incomplete"
	SetupCategoryDynamicRegistrationUnsupported SetupCategory = "dynamic_registration_unsupported"
	SetupCategoryProviderAuthorizationRejected  SetupCategory = "provider_authorization_rejected"
	SetupCategoryTemporarilyUnavailable         SetupCategory = "temporarily_unavailable"
)

var allSetupCategories = []SetupCategory{
	SetupCategoryInvalidURL,
	SetupCategoryUnsafeTargetOrRedirect,
	SetupCategoryUnreachable,
	SetupCategoryTimeout,
	SetupCategoryInvalidMCPResponse,
	SetupCategoryAuthenticationRequired,
	SetupCategoryConfigurationRequired,
	SetupCategoryOAuthMetadataIncomplete,
	SetupCategoryDynamicRegistrationUnsupported,
	SetupCategoryProviderAuthorizationRejected,
	SetupCategoryTemporarilyUnavailable,
}

func setupCategoryEnumValues() []any {
	values := make([]any, 0, len(allSetupCategories))
	for _, category := range allSetupCategories {
		values = append(values, string(category))
	}
	return values
}

type setupDiagnosticError struct {
	category SetupCategory
	cause    error
}

func (e *setupDiagnosticError) Error() string {
	if e == nil || e.cause == nil {
		return "platform mcp setup diagnostic unavailable"
	}
	return e.cause.Error()
}

func (e *setupDiagnosticError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func setupFailure(category SetupCategory, cause error) error {
	if cause == nil {
		return nil
	}
	return &setupDiagnosticError{category: category, cause: cause}
}

func setupCategoryFromError(err error) SetupCategory {
	if diagnostic, ok := errors.AsType[*setupDiagnosticError](err); ok && diagnostic != nil {
		return diagnostic.category
	}
	return ""
}

// isConnectivitySetupCategory reports whether a direct remote inspection failed
// only because the server did not answer as an MCP server. The caller
// may force these; an invalid URL or an unsafe target always refuses.
func isConnectivitySetupCategory(category SetupCategory) bool {
	return connectivityWarning(category) != ""
}

// connectivityWarning says what is wrong with a server that can be saved
// although it failed its connection check. It is empty for every category that
// is not a connectivity failure.
func connectivityWarning(category SetupCategory) string {
	const consequence = " It won't work until this is fixed, and whether it needs sign-in is not known yet."
	switch category {
	case SetupCategoryUnreachable:
		return "Speakeasy could not connect to this MCP server." + consequence
	case SetupCategoryTimeout:
		return "This MCP server did not answer in time." + consequence
	case SetupCategoryTemporarilyUnavailable:
		return "The connection check for this MCP server could not be completed." + consequence
	case SetupCategoryInvalidMCPResponse:
		return "That URL answered, but not as a Streamable HTTP MCP server." + consequence
	default:
		return ""
	}
}

// sanitizedSetupFailure keeps only a category and the established broad
// sentinel when an HTTP client wraps a redirect or transport failure. This
// prevents target URLs and provider-specific text from crossing the boundary.
func sanitizedSetupFailure(err error) error {
	category := setupCategoryFromError(err)
	if errors.Is(err, ErrDirectRemoteRejected) {
		return setupFailure(category, ErrDirectRemoteRejected)
	}
	return setupFailure(category, ErrDirectRemoteUnavailable)
}

// setupCategoryFromInspection classifies a direct remote inspection. A provider
// offering either automatic client registration path (dynamic client
// registration or a Client ID Metadata Document) only needs the user to sign
// in; one advertising OAuth with neither needs a client set up by hand.
func setupCategoryFromInspection(inspection DirectRemoteInspection) SetupCategory {
	if inspection.Authentication != "authentication_required" {
		return ""
	}
	switch inspection.OAuthDiscovery {
	case oauthDiscoveryAvailableDCR, oauthDiscoveryAvailableCIMD:
		return SetupCategoryAuthenticationRequired
	case oauthDiscoveryAvailable:
		return SetupCategoryDynamicRegistrationUnsupported
	default:
		return SetupCategoryOAuthMetadataIncomplete
	}
}

// Automatic client registration paths reported by inspect_mcp_candidate.
const (
	AutomaticClientRegistrationDCR  = "dynamic_client_registration"
	AutomaticClientRegistrationCIMD = "client_id_metadata_document"
	AutomaticClientRegistrationNone = "none"
)

// automaticClientRegistrationFromInspection names how the AI Control Plane can
// obtain an OAuth client for an endpoint that requires sign-in, so an agent can
// describe the path accurately. It is empty when no sign-in is required.
func automaticClientRegistrationFromInspection(inspection DirectRemoteInspection) string {
	if inspection.Authentication != "authentication_required" {
		return ""
	}
	switch inspection.OAuthDiscovery {
	case oauthDiscoveryAvailableDCR:
		return AutomaticClientRegistrationDCR
	case oauthDiscoveryAvailableCIMD:
		return AutomaticClientRegistrationCIMD
	default:
		return AutomaticClientRegistrationNone
	}
}

// ClassifyReadinessProbeFailure separates transport failures from invalid MCP
// responses without exposing the underlying network or protocol error. It is
// exported for provider adapters in child packages; callers receive only the
// closed state and evidence code, never the original error.
func ClassifyReadinessProbeFailure(err error) (ReadinessState, string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return ReadinessUnreachable, "probe_timeout"
	}
	if networkError, ok := errors.AsType[net.Error](err); ok {
		if networkError.Timeout() {
			return ReadinessUnreachable, "probe_timeout"
		}
		return ReadinessUnreachable, "probe_unreachable"
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return ReadinessUnsupported, "invalid_mcp_response"
	}
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return ReadinessUnsupported, "invalid_mcp_response"
	}
	if protocolError, ok := errors.AsType[*jsonrpc.Error](err); ok {
		switch protocolError.Code {
		case jsonrpc.CodeParseError, jsonrpc.CodeInvalidRequest, jsonrpc.CodeInvalidParams:
			return ReadinessUnsupported, "invalid_mcp_response"
		}
	}
	// Unknown failures remain transport failures here. Producers that know an
	// error crossed a valid HTTP response boundary classify that stage before
	// delegating to this fallback.
	return ReadinessUnreachable, "probe_failed"
}

// IsReadinessMCPErrorResponse reports whether an SDK error preserves a
// well-formed server-authored JSON-RPC error. Provider adapters use it to avoid
// treating a valid error response as malformed protocol data.
func IsReadinessMCPErrorResponse(err error) bool {
	_, ok := errors.AsType[*jsonrpc.Error](err)
	return ok
}

func setupCategoryFromReadiness(readiness Readiness) SetupCategory {
	if readiness.State == ReadinessReady {
		return ""
	}
	switch readiness.EvidenceCode {
	case "invalid_url":
		return SetupCategoryInvalidURL
	case "redirect_rejected", "unsafe_target_or_redirect":
		return SetupCategoryUnsafeTargetOrRedirect
	case "probe_timeout":
		return SetupCategoryTimeout
	case "probe_failed", "probe_unreachable":
		return SetupCategoryUnreachable
	case "invalid_mcp_response", "initialize_response_too_large":
		return SetupCategoryInvalidMCPResponse
	case "tools_list_response_too_large", "probe_temporarily_unavailable":
		return SetupCategoryTemporarilyUnavailable
	case "readiness_not_managed":
		return ""
	case "upstream_authorization_required", "no_valid_authorization", ReadinessEvidenceIdentityChainingConfigured:
		return SetupCategoryAuthenticationRequired
	case "required_header_missing", "request_header_not_supported", "multiple_upstream_identity_providers", "upstream_identity_provider_not_configured", "no_reviewed_client":
		return SetupCategoryConfigurationRequired
	case "oauth_metadata_incomplete":
		return SetupCategoryOAuthMetadataIncomplete
	case "dynamic_registration_unsupported":
		return SetupCategoryDynamicRegistrationUnsupported
	case "upstream_authorization_rejected", "provider_authorization_rejected":
		return SetupCategoryProviderAuthorizationRejected
	case "readiness_unavailable":
		return SetupCategoryTemporarilyUnavailable
	}

	switch readiness.State {
	case ReadinessReady:
		return ""
	case ReadinessNeedsProviderSetup:
		return SetupCategoryOAuthMetadataIncomplete
	case ReadinessNeedsGramAuthorization:
		return SetupCategoryAuthenticationRequired
	case ReadinessAuthFailed, ReadinessUnauthorized:
		return SetupCategoryProviderAuthorizationRejected
	case ReadinessNeedsConfiguration:
		return SetupCategoryConfigurationRequired
	case ReadinessUnreachable:
		return SetupCategoryUnreachable
	case ReadinessUnsupported:
		return SetupCategoryInvalidMCPResponse
	case ReadinessGuideUnavailable:
		return ""
	default:
		return SetupCategoryTemporarilyUnavailable
	}
}

func inspectionFailureActions(category SetupCategory) []RepairAction {
	switch category {
	case SetupCategoryInvalidURL, SetupCategoryUnsafeTargetOrRedirect:
		return []RepairAction{{Kind: "review_remote_url", Label: "Use a public HTTPS MCP endpoint without credentials in the URL"}}
	case SetupCategoryInvalidMCPResponse:
		return []RepairAction{{Kind: "review_remote_endpoint", Label: "Check that the URL serves MCP over Streamable HTTP"}}
	case SetupCategoryUnreachable, SetupCategoryTimeout, SetupCategoryTemporarilyUnavailable:
		return []RepairAction{{Kind: "retry_inspection", Label: "Check this MCP server again shortly"}}
	default:
		return nil
	}
}

// connectivityWarningActions offers the two ways on from a failed connection
// check: fix or retry it, or add the server anyway.
func connectivityWarningActions(category SetupCategory) []RepairAction {
	return append(inspectionFailureActions(category), RepairAction{Kind: "continue_registration", Label: "If the user agrees, add this MCP server anyway with register_remote_mcp and force: true"})
}

func inspectionResultActions(category SetupCategory) []RepairAction {
	switch category {
	case SetupCategoryAuthenticationRequired, SetupCategoryConfigurationRequired, SetupCategoryOAuthMetadataIncomplete, SetupCategoryDynamicRegistrationUnsupported, SetupCategoryProviderAuthorizationRejected:
		return []RepairAction{{Kind: "continue_registration", Label: "Choose a project and add this MCP server before finishing its sign-in setup"}}
	default:
		return nil
	}
}

func setupRepairActions(category SetupCategory, state ReadinessState) []RepairAction {
	if category == "" && (state == ReadinessReady || state == ReadinessUnsupported) {
		return []RepairAction{}
	}

	switch category {
	case SetupCategoryInvalidURL, SetupCategoryUnsafeTargetOrRedirect:
		return []RepairAction{{Kind: "review_remote_url", Label: "Review this MCP server's HTTPS URL in the dashboard"}}
	case SetupCategoryInvalidMCPResponse:
		return []RepairAction{{Kind: "retry_readiness", Label: "Check the MCP server endpoint, then check again"}}
	case SetupCategoryAuthenticationRequired, SetupCategoryConfigurationRequired, SetupCategoryOAuthMetadataIncomplete, SetupCategoryDynamicRegistrationUnsupported, SetupCategoryProviderAuthorizationRejected:
		return []RepairAction{{Kind: "continue_dashboard_setup", Label: "Finish this MCP server's source and sign-in setup in the dashboard"}}
	case SetupCategoryUnreachable, SetupCategoryTimeout, SetupCategoryTemporarilyUnavailable:
		return []RepairAction{{Kind: "retry_readiness", Label: "Check again whether this MCP server is working"}}
	}

	return repairActions(state)
}
