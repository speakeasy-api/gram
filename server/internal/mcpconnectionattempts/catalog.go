package mcpconnectionattempts

import (
	"maps"
	"slices"
)

// Outcome is the overall result of an attempt, stored on its final step only.
type Outcome string

const (
	OutcomeConnected Outcome = "connected"
	OutcomeFailed    Outcome = "failed"
	OutcomeBlocked   Outcome = "blocked"
	OutcomeDeclined  Outcome = "declined"

	// OutcomeAbandoned is an attempt with no final row. Readers derive it, so
	// the recorder has no way to write it.
	OutcomeAbandoned Outcome = "abandoned"
)

// allOutcomes are every Outcome.
var allOutcomes = []Outcome{OutcomeConnected, OutcomeFailed, OutcomeBlocked, OutcomeDeclined, OutcomeAbandoned}

// WhoFixes is the party that has to act, not necessarily the one that caused it.
type WhoFixes string

const (
	WhoNobody    WhoFixes = ""
	WhoPerson    WhoFixes = "person"
	WhoAdmin     WhoFixes = "admin"
	WhoProvider  WhoFixes = "provider"
	WhoApp       WhoFixes = "app"
	WhoSpeakeasy WhoFixes = "speakeasy"
)

// WhoToAsk is the plain-language pointer shown for each party.
func (w WhoFixes) WhoToAsk() string {
	switch w {
	case WhoPerson:
		return "You can do this yourself."
	case WhoAdmin:
		return "Ask your Speakeasy admin."
	case WhoProvider:
		return "Ask your admin to check with the service provider."
	case WhoApp:
		return "Ask the team that makes your AI app."
	case WhoSpeakeasy:
		return "Contact Speakeasy support."
	case WhoNobody:
		return ""
	default:
		return ""
	}
}

// Contact names the party to start with, for staff: who owns the fix, not what fixes it.
func (w WhoFixes) Contact() string {
	switch w {
	case WhoPerson:
		return "each person"
	case WhoAdmin:
		return "an organization admin"
	case WhoProvider:
		return "the service provider, through an organization admin"
	case WhoApp:
		return "the team that makes the AI app"
	case WhoSpeakeasy:
		return "Speakeasy support"
	case WhoNobody:
		return ""
	default:
		return ""
	}
}

// Step names a stage of an attempt. Counts are comparable only within a step.
type Step struct{ name string }

// String is the stored value.
func (s Step) String() string { return s.name }

var (
	StepInboundAuthorize = Step{"inbound_authorize"}
	StepInboundSignIn    = Step{"inbound_sign_in"}
	StepInboundConsent   = Step{"inbound_consent"}
	StepInboundToken     = Step{"inbound_token"}
	StepProviderSignIn   = Step{"provider_sign_in"}
	StepProviderToken    = Step{"provider_token"}
	StepProviderRefresh  = Step{"provider_refresh"}
	StepSignInRenewal    = Step{"sign_in_renewal"}
	StepUpstreamEMA      = Step{"upstream_ema"}
	StepMCPRequest       = Step{"mcp_request"}
	StepDiscoveryListing = Step{"discovery_listing"}
	StepDiscoveryMember  = Step{"discovery_member"}
)

// allSteps are every Step.
var allSteps = []Step{
	StepInboundAuthorize, StepInboundSignIn, StepInboundConsent, StepInboundToken, StepProviderSignIn,
	StepProviderToken, StepProviderRefresh, StepSignInRenewal, StepUpstreamEMA, StepMCPRequest,
	StepDiscoveryListing, StepDiscoveryMember,
}

// Happened is what a call site says about a step: a success Result, or a Code
// for anything else. Only this package implements it.
type Happened interface {
	happened()
}

// Result is how a step succeeded. Failure results are not exported: the catalog
// sets them from the code, so a failed step cannot be recorded as a success.
type Result struct{ name string }

func (Result) happened() {}

// String is the stored value.
func (r Result) String() string { return r.name }

var (
	ResultAccepted                = Result{"accepted"}
	ResultSignedIn                = Result{"signed_in"}
	ResultCodeIssued              = Result{"code_issued"}
	ResultRefreshed               = Result{"refreshed"}
	ResultRefreshReplayed         = Result{"refresh_replayed"}
	ResultAdoptedConcurrentWinner = Result{"adopted_concurrent_winner"}
	ResultRenewed                 = Result{"renewed"}
	ResultAssertionIssued         = Result{"assertion_issued"}
	ResultAllowed                 = Result{"allowed"}
	ResultListed                  = Result{"listed"}
	ResultComplete                = Result{"complete"}
	ResultReviewShown             = Result{"review_shown"}

	resultPartial       = Result{"partial"}
	resultFailed        = Result{"failed"}
	resultPolicyBlocked = Result{"policy_blocked"}
	resultDeclined      = Result{"declined"}
	resultNeedsSignIn   = Result{"needs_sign_in"}
	resultNeedsConsent  = Result{"needs_consent"}
)

// Code is a stable reason code. Codes are append-only: rows and dashboards
// outlive a release, so never rename or remove one. Declare a new one below with
// define and add it to the end of frozenCodes in the test.
type Code struct{ name string }

func (Code) happened() {}

// String is the stored value.
func (c Code) String() string { return c.name }

// Meaning is what a code stands for and what a person reads about it. It is
// the only source of who fixes it and of the message.
type Meaning struct {
	// Outcome is the attempt's result when this code ends it.
	Outcome Outcome

	// WhoFixes is the party to act.
	WhoFixes WhoFixes

	// WhatHappened says what went wrong in one short sentence.
	WhatHappened string

	// WhatToDo says what to do next in one short sentence.
	WhatToDo string

	// WhatHappenedForAdmin says what happened for an organization administrator, in the third person.
	WhatHappenedForAdmin string

	// Technical is a precise technical fact for administrators, empty when the code's causes share none.
	Technical string

	result Result
}

var catalog = map[string]Meaning{}

// MeaningOf returns the meaning of a stored reason.
func MeaningOf(reason string) (Meaning, bool) {
	meaning, ok := catalog[reason]
	if ok {
		admin := adminMeanings[Code{reason}]
		meaning.WhatHappenedForAdmin, meaning.Technical = admin.whatHappened, admin.technical
	}
	return meaning, ok
}

// Codes returns every stored reason code, sorted.
func Codes() []string {
	return slices.Sorted(maps.Keys(catalog))
}

func define(name string, outcome Outcome, who WhoFixes, what, todo string) Code {
	return defineResult(name, resultFor(outcome), outcome, who, what, todo)
}

func defineResult(name string, result Result, outcome Outcome, who WhoFixes, what, todo string) Code {
	if _, duplicate := catalog[name]; duplicate {
		panic("duplicate connection attempt code: " + name)
	}
	catalog[name] = Meaning{Outcome: outcome, WhoFixes: who, WhatHappened: what, WhatToDo: todo, WhatHappenedForAdmin: "", Technical: "", result: result}
	return Code{name}
}

func resultFor(outcome Outcome) Result {
	switch outcome {
	case OutcomeBlocked:
		return resultPolicyBlocked
	case OutcomeDeclined:
		return resultDeclined
	case OutcomeConnected:
		return ResultComplete
	case OutcomeFailed, OutcomeAbandoned:
		return resultFailed
	default:
		return resultFailed
	}
}

// Each line is the code, its outcome, who fixes it, what happened, what to do.
var (

	// App signs in to Speakeasy.
	CodeCIMDAdmissionDenied      = define("cimd_admission_denied", OutcomeBlocked, WhoAdmin, "This server does not allow this app to connect this way.", "Ask for this app to be allowed.")
	CodeRegistrationDisabled     = define("registration_disabled", OutcomeBlocked, WhoAdmin, "This server does not let apps register themselves.", "Ask for this app to be registered for you, or for self-registration to be turned on.")
	CodeAIToolBlocked            = define("ai_tool_blocked", OutcomeBlocked, WhoAdmin, "Your organization has blocked this AI app.", "Use an approved app, or ask for this one to be approved.")
	CodeNotOrgMember             = define("not_org_member", OutcomeBlocked, WhoAdmin, "This account is not a member of the organization.", "Ask to be added to the organization.")
	CodeNoServerAccess           = define("no_server_access", OutcomeBlocked, WhoAdmin, "This account does not have access to this server.", "Ask for access to the server.")
	CodeNetworkDenied            = define("network_denied", OutcomeBlocked, WhoAdmin, "Your organization only allows this server from certain networks.", "Connect from an allowed network, or ask for yours to be added.")
	CodeCustomDomainRequired     = define("custom_domain_required", OutcomeBlocked, WhoPerson, "This server only works through its custom domain.", "Connect using the server's custom domain address.")
	CodeCustomDomainNotReady     = define("custom_domain_not_ready", OutcomeFailed, WhoAdmin, "This server's custom domain is not ready yet.", "Finish verifying the custom domain, then try again.")
	CodeIDPUnavailable           = define("idp_unavailable", OutcomeFailed, WhoSpeakeasy, "The sign-in service could not be reached.", "Try again in a few minutes.")
	CodeAIToolCheckUnavailable   = define("ai_tool_check_unavailable", OutcomeFailed, WhoSpeakeasy, "We could not check whether this app is allowed.", "Try again in a few minutes.")
	CodeCIMDFetchFailed          = define("cimd_fetch_failed", OutcomeFailed, WhoApp, "We could not read this app's public details.", "Try again later. If it keeps failing, the app needs fixing.")
	CodeCIMDMetadataInvalid      = define("cimd_metadata_invalid", OutcomeFailed, WhoApp, "This app's public details are not valid.", "Update the app, or report the problem to its makers.")
	CodeRegistrationInvalid      = define("registration_invalid", OutcomeFailed, WhoApp, "This app could not register with the server.", "Update the app, or report the problem to its makers.")
	CodeUnknownClientID          = define("unknown_client_id", OutcomeFailed, WhoPerson, "The server does not recognize this app.", "Remove the server from your app and add it again.")
	CodeRedirectURIMismatch      = define("redirect_uri_mismatch", OutcomeFailed, WhoApp, "The app asked to return to an address it did not register.", "Update the app, or report the problem to its makers.")
	CodeRedirectHostDenied       = define("redirect_host_denied", OutcomeBlocked, WhoAdmin, "This sign-in does not allow the address this app uses to finish signing in.", "Ask your admin to check the allowed addresses for this sign-in.")
	CodeRedirectURIBlocked       = define("redirect_uri_blocked", OutcomeFailed, WhoApp, "The app asked to return to an address that is not allowed.", "Report the problem to the app's makers.")
	CodeResourceMismatch         = define("resource_mismatch", OutcomeFailed, WhoApp, "The app asked to connect to a different server than this one.", "Check the server address set in your app.")
	CodePKCEMismatch             = define("pkce_mismatch", OutcomeFailed, WhoApp, "The app could not complete a sign-in safety check.", "Try again. If it keeps failing, the app needs fixing.")
	CodeCodeNotFoundOrExpired    = define("code_not_found_or_expired", OutcomeFailed, WhoApp, "The app took too long to finish signing in, or tried twice.", "Try connecting again.")
	CodeServerNotFound           = define("server_not_found", OutcomeFailed, WhoPerson, "We could not find a server at this address.", "Check the address. If it looks right, ask your admin.")
	CodeExpired                  = define("expired", OutcomeFailed, WhoPerson, "This sign-in has expired.", "Start connecting again.")
	CodeSessionChanged           = define("session_changed", OutcomeFailed, WhoPerson, "We could not match this sign-in to the account and browser it was meant for.", "Start again in one browser with cookies on, using the right account.")
	CodeClientAuthFailed         = define("client_authentication_failed", OutcomeFailed, WhoApp, "The app could not prove its identity.", "Update the app, or report the problem to its makers.")
	CodeSignInProviderError      = define("sign_in_provider_error", OutcomeFailed, WhoProvider, "The sign-in service sent back an error.", "Try again. If it keeps happening, check the sign-in service.")
	CodeReviewCanceled           = define("review_canceled", OutcomeDeclined, WhoPerson, "The tool review was canceled, so your tools did not change.", "Connect again if you still want the changes.")
	CodeConnectionCatalogExpired = define("connection_catalog_expired", OutcomeFailed, WhoPerson, "The tools approved for this connection are out of date.", "Reconnect to the server and approve its tools again.")
	CodeCanceled                 = define("canceled", OutcomeDeclined, WhoPerson, "The sign-in was canceled.", "Connect again if you still want access.")

	// Enterprise-managed sign-in to Speakeasy.
	CodeEndpointNotAgentAddressable    = define("endpoint_not_agent_addressable", OutcomeBlocked, WhoAdmin, "This gateway doesn't accept this kind of connection.", "Ask for it to be allowed.")
	CodeGatewayMachineAccessDisabled   = define("gateway_machine_access_disabled", OutcomeBlocked, WhoSpeakeasy, "Machine access was not yet enabled for this organization when the attempt ran.", "Retry now and check the new attempt if it fails.")
	CodeOrganizationGatewayPeopleOnly  = define("organization_gateway_people_only", OutcomeBlocked, WhoAdmin, "The organization gateway serves people only. It does not accept workloads or agents.", "Use a project gateway or connect to the server directly.")
	CodeSubjectNotAdmitted             = define("subject_not_admitted", OutcomeBlocked, WhoAdmin, "This identity is not allowed to connect here.", "Ask for this identity to be allowed.")
	CodeClientNotCIMD                  = define("client_not_cimd", OutcomeBlocked, WhoApp, "This app cannot use this kind of sign-in.", "Use an app that publishes its details at a public address.")
	CodeSubjectNotProvisioned          = define("subject_not_provisioned", OutcomeBlocked, WhoAdmin, "This account is not set up in the organization's directory.", "Ask to be added to the directory and the organization.")
	CodeInvalidRequest                 = define("invalid_request", OutcomeFailed, WhoApp, "The app sent a request we could not understand.", "Update the app, or report the problem to its makers.")
	CodeResourceNotAvailable           = define("resource_not_available", OutcomeFailed, WhoAdmin, "This account has no server it can use here.", "Ask for access to a server.")
	CodeAssertionInvalid               = define("assertion_invalid", OutcomeFailed, WhoApp, "The app's sign-in proof was not accepted.", "Try again. If it keeps failing, the app needs fixing.")
	CodeAssertionOther                 = define("assertion_other", OutcomeFailed, WhoSpeakeasy, "The sign-in proof was refused for a reason we have not named yet.", "Report this so we can give it a clear reason.")
	CodeUpstreamCredentialChoice       = define("upstream_credential_choice", OutcomeFailed, WhoApp, "The app asked for a server sign-in this organization does not accept.", "Update the app. If that does not help, ask your admin.")
	CodeUpstreamSignInNotSetUp         = define("upstream_sign_in_not_set_up", OutcomeFailed, WhoAdmin, "This server's sign-in with the service is not set up.", "Set up the service's sign-in for this server.")
	CodeIssuerNotTrusted               = define("issuer_not_trusted", OutcomeFailed, WhoAdmin, "Speakeasy is not set up to trust this sign-in service.", "Add the trust link in the organization's settings.")
	CodeAssertionVerifierMisconfigured = define("assertion_verifier_misconfigured", OutcomeFailed, WhoSpeakeasy, "An internal sign-in check is not set up correctly.", "Report this problem.")
	CodeAssertionCheckUnavailable      = define("assertion_check_unavailable", OutcomeFailed, WhoSpeakeasy, "We could not check this sign-in right now.", "Try again in a few minutes.")

	// Provider sign-in.
	CodeProviderOAuthInvalidClient = define("provider_oauth_invalid_client", OutcomeFailed, WhoAdmin, "The service rejected Speakeasy's sign-in details for it.", "Check the client ID and secret set for this service.")
	CodeProviderOAuthInvalidScope  = define("provider_oauth_invalid_scope", OutcomeFailed, WhoAdmin, "The service rejected the access we asked for.", "Check the sign-in setup for this service.")
	CodeProviderOAuthInvalidGrant  = define("provider_oauth_invalid_grant", OutcomeFailed, WhoPerson, "The service did not accept this sign-in.", "Try signing in again.")
	CodeProviderDenied             = define("provider_denied", OutcomeDeclined, WhoPerson, "The service refused the sign-in, or you canceled it.", "Try again. If it keeps happening, ask your admin.")
	CodeIssuerMismatch             = define("issuer_mismatch", OutcomeFailed, WhoAdmin, "The sign-in answer came from a different service than expected.", "Check the sign-in address set for this service.")
	CodeConnectionChanged          = define("connection_changed", OutcomeFailed, WhoPerson, "This sign-in no longer matches the connection.", "Start connecting again. If it keeps happening, ask your admin.")
	CodeUnrenewableToken           = define("unrenewable_token", OutcomeFailed, WhoAdmin, "The service gave a sign-in that expires and cannot be renewed.", "Set the service up to allow renewing sign-ins.")
	CodeRejectedByMember           = define("rejected_by_member", OutcomeFailed, WhoAdmin, "Sign-in worked, but the server rejected the new access.", "Check the server accepts sign-ins from this service.")
	CodeProviderRateLimited        = define("provider_rate_limited", OutcomeFailed, WhoProvider, "The service is limiting requests right now.", "Wait a few minutes and try again.")
	CodeProviderUnavailable        = define("provider_unavailable", OutcomeFailed, WhoProvider, "The service is temporarily unavailable.", "Wait a few minutes and try again.")
	CodeProviderServerError        = define("provider_server_error", OutcomeFailed, WhoProvider, "The service had an error.", "Wait a few minutes and try again.")
	CodeProviderUnreachable        = define("provider_unreachable", OutcomeFailed, WhoProvider, "We could not reach the service.", "Wait a few minutes and try again.")
	CodeLoginExpired               = define("login_expired", OutcomeFailed, WhoPerson, "A newer sign-in replaced this one.", "Finish the most recent sign-in, or start again.")
	CodeSharedCredentialRejected   = define("shared_credential_rejected", OutcomeFailed, WhoAdmin, "The server rejected your organization's shared sign-in.", "Update the shared credential for this server.")
	CodeStaticKeyRejected          = define("static_key_rejected", OutcomeFailed, WhoAdmin, "The server rejected the saved key.", "Update the key for this server.")

	// Upstream enterprise-managed sign-in.
	CodeConfigurationRequired    = define("configuration_required", OutcomeFailed, WhoAdmin, "Company-managed sign-in is not fully set up for this server.", "Finish the setup for this server.")
	CodeAccessDenied             = define("access_denied", OutcomeBlocked, WhoAdmin, "Your company sign-in service refused access to this server.", "Check this person is assigned to the app there.")
	CodeScopePolicyDenied        = define("scope_policy_denied", OutcomeBlocked, WhoAdmin, "Your company sign-in service refused these permissions.", "Check the permissions allowed for this server.")
	CodeInvalidTarget            = define("invalid_target", OutcomeFailed, WhoAdmin, "Your company sign-in service does not know this server.", "Check the server's connection in the sign-in service.")
	CodeMalformedAssertion       = define("malformed_assertion", OutcomeFailed, WhoAdmin, "The sign-in proof did not match this server's setup.", "Check the sign-in setup for this server.")
	CodeInsufficientScope        = define("insufficient_scope", OutcomeFailed, WhoAdmin, "The sign-in did not include the permissions needed.", "Check the permissions allowed for this server.")
	CodeMalformedResponse        = define("malformed_response", OutcomeFailed, WhoAdmin, "The sign-in service sent an answer we could not read.", "Check the sign-in setup for this server.")
	CodeEMAProviderRejected      = define("ema_provider_rejected", OutcomeFailed, WhoAdmin, "The service refused the managed sign-in.", "Check the service's setup for managed sign-in.")
	CodeTransientFailure         = define("transient_failure", OutcomeFailed, WhoSpeakeasy, "A temporary problem stopped the sign-in.", "Try again in a few minutes.")
	CodeIDPTransientFailure      = define("idp_transient_failure", OutcomeFailed, WhoProvider, "Your sign-in service had a temporary problem.", "Try again in a few minutes.")
	CodeProviderTransientFailure = define("provider_transient_failure", OutcomeFailed, WhoProvider, "The service had a temporary problem.", "Try again in a few minutes.")
	CodeReauthenticationRequired = define("reauthentication_required", OutcomeFailed, WhoPerson, "Your company sign-in is missing or has expired.", "Sign in again.")
	CodeIneligibleIdentity       = define("ineligible_identity", OutcomeBlocked, WhoAdmin, "This account cannot be used for company-managed sign-in here.", "Use an allowed account, or ask your admin to allow this one.")
	CodeUnmanagedAccount         = define("unmanaged_account", OutcomeBlocked, WhoPerson, "You signed in to Speakeasy with an account your company doesn't manage.", "Use your own account for the service, or sign out of Speakeasy and use a company account.")

	// Every MCP request.
	CodeToolPermissionDenied       = define("tool_permission_denied", OutcomeBlocked, WhoAdmin, "This person is not allowed to use this tool.", "Ask for permission to use the tool.")
	CodeMCPToolCallsPaused         = define("mcp_tool_calls_paused", OutcomeBlocked, WhoAdmin, "Tool use has been paused for this server.", "Ask when tool use will be turned back on.")
	CodePolicyBlocked              = define("policy_blocked", OutcomeBlocked, WhoAdmin, "An organization policy stopped this request.", "Ask about the policy if you think this is wrong.")
	CodeUsageLimitReached          = define("usage_limit_reached", OutcomeBlocked, WhoAdmin, "The organization reached its usage limit.", "Ask for the limit to be raised.")
	CodeToolNotApproved            = define("tool_not_approved", OutcomeBlocked, WhoPerson, "This tool was not picked when you connected.", "Connect again and pick this tool.")
	CodeInvalidBearerToken         = define("invalid_bearer_token", OutcomeFailed, WhoPerson, "Your sign-in for this server is no longer valid.", "Connect to the server again.")
	CodeAuthCheckUnavailable       = define("auth_check_unavailable", OutcomeFailed, WhoSpeakeasy, "We could not check your sign-in right now.", "Try again in a few minutes. You do not need to sign in again.")
	CodeInvalidRemoteSession       = define("invalid_remote_session", OutcomeFailed, WhoPerson, "You don't have a usable connection to this service for this request.", "Connect to the service, or choose another connection if you have one.")
	CodeCredentialMisconfigured    = define("credential_misconfigured", OutcomeFailed, WhoAdmin, "The connection to this service is not set up correctly.", "Check the connection settings for this server.")
	CodeRemoteSessionUnavailable   = define("remote_session_unavailable", OutcomeFailed, WhoProvider, "The service's sign-in system is temporarily unavailable.", "Wait a few minutes and try again.")
	CodeProviderRejected           = define("provider_rejected", OutcomeFailed, WhoPerson, "The service rejected your access.", "Reconnect. If it keeps happening, ask your admin.")
	CodeTunnelAtCapacity           = define("tunnel_at_capacity", OutcomeFailed, WhoAdmin, "The private connection is at capacity.", "Try again shortly. If it keeps happening, check the tunnel capacity.")
	CodeTunnelUnavailable          = define("tunnel_unavailable", OutcomeFailed, WhoAdmin, "The private connection is down.", "Check that its tunnel is running.")
	CodeKillswitchCheckUnavailable = define("killswitch_check_unavailable", OutcomeFailed, WhoSpeakeasy, "We could not check whether tool use is allowed.", "Try again in a few minutes.")
	CodeMemberToolsMissing         = defineResult("member_tools_missing", resultPartial, OutcomeFailed, WhoAdmin, "Some of this gateway's servers did not list their tools.", "Check those servers' status on the gateway.")
	CodeCallerCredentialMissing    = define("caller_credential_missing", OutcomeFailed, WhoPerson, "This server needs your own credentials, and your app did not send them.", "Add your credentials in your app's settings for this server.")

	// Refresh.
	CodeRefreshedUnverified              = defineResult("refreshed_unverified", ResultRefreshed, OutcomeConnected, WhoAdmin, "The sign-in was renewed, but the service could not be checked.", "If tool calls fail, check the service's connection.")
	CodeRefreshTokenExpired              = define("refresh_token_expired", OutcomeFailed, WhoPerson, "Your sign-in reached its time limit.", "Connect to the server again.")
	CodeSignInRevoked                    = define("sign_in_revoked", OutcomeFailed, WhoPerson, "Your sign-in was ended.", "Connect again. If it keeps happening, ask your admin.")
	CodeRefreshTokenRevoked              = define("refresh_token_revoked", OutcomeFailed, WhoPerson, "This connection was ended.", "Connect to the server again.")
	CodeRefreshTokenUnknownOrAlreadyUsed = define("refresh_token_unknown_or_already_used", OutcomeFailed, WhoPerson, "The app used an old or unknown sign-in.", "Connect to the server again.")
	CodeUpstreamReconnectRequired        = define("upstream_reconnect_required", OutcomeFailed, WhoPerson, "Your connection to the service needs renewing.", "Reconnect to the service.")
	CodeUpstreamEMARefused               = define("upstream_ema_refused", OutcomeFailed, WhoAdmin, "The service refused to renew the managed sign-in.", "Check the service's setup for managed sign-in.")
	CodeInvalidGrant                     = define("invalid_grant", OutcomeFailed, WhoPerson, "The service no longer accepts this sign-in.", "Reconnect to the service.")
	CodeRefreshInvalidClient             = define("refresh_invalid_client", OutcomeFailed, WhoPerson, "The service no longer recognizes this connection.", "Reconnect to the service.")
	CodeNoGrant                          = define("no_grant", OutcomeFailed, WhoPerson, "There is no saved sign-in to renew.", "Reconnect to the service.")
	CodeRefreshRejected                  = define("refresh_rejected", OutcomeFailed, WhoAdmin, "The service refused to renew the connection.", "Check the connection settings for this service.")
	CodeInternalError                    = define("internal_error", OutcomeFailed, WhoSpeakeasy, "Something went wrong on our side.", "Contact Speakeasy support.")
	CodeOfflineNotRequested              = define("offline_not_requested", OutcomeFailed, WhoAdmin, "Company sign-in is not set to stay signed in.", "Turn on offline access in the sign-in setup.")
	CodeOfflineUnsupported               = define("offline_unsupported", OutcomeFailed, WhoAdmin, "The company sign-in service cannot keep people signed in.", "Check whether the sign-in service can allow offline access.")
	CodeRenewalRefused                   = define("renewal_refused", OutcomeFailed, WhoPerson, "The company sign-in service did not allow staying signed in.", "Sign in again when asked.")
	CodeRenewalMisconfigured             = define("renewal_misconfigured", OutcomeFailed, WhoAdmin, "Company sign-in renewal is not set up correctly.", "Check the sign-in setup for this organization.")
	CodeInvalidIdentity                  = define("invalid_identity", OutcomeFailed, WhoAdmin, "The company sign-in did not return a usable identity.", "Check the sign-in setup for this organization.")
	CodeRenewalRetryable                 = define("renewal_retryable", OutcomeFailed, WhoProvider, "The company sign-in service had a brief problem.", "Try again in a minute.")
	CodeRenewalAmbiguous                 = define("renewal_ambiguous", OutcomeFailed, WhoPerson, "We could not tell if your company sign-in was renewed.", "Sign in again.")

	// Gateway members.
	CodeNeedsSignIn        = defineResult("needs_sign_in", resultNeedsSignIn, OutcomeBlocked, WhoPerson, "You need to sign in to this service.", "Connect to the service.")
	CodeConsentNotApproved = defineResult("consent_not_approved", resultNeedsConsent, OutcomeBlocked, WhoPerson, "This server needs your approval for this connection.", "Connect again and approve the server.")
	CodeCatalogTooLarge    = define("catalog_too_large", OutcomeFailed, WhoAdmin, "The tools for this connection are too large to approve.", "Choose fewer tools if you can, or ask for some to be removed.")
	CodeApprovalNeedsAdmin = define("approval_needs_admin", OutcomeFailed, WhoAdmin, "This server changed, and the person can't approve it again.", "Check their access and the server's sign-in setup.")

	// Refresh refusals.
	CodeRefreshTokenClientMismatch = define("refresh_token_client_mismatch", OutcomeFailed, WhoApp, "The app sent a sign-in that belongs to a different app.", "Update the app, or report the problem to its makers.")
	CodeRefreshTokenUsedByOtherApp = define("refresh_token_used_by_other_app", OutcomeFailed, WhoPerson, "This connection ended because another app used its sign-in.", "Connect to the server again. If it keeps happening, report it to the app's makers.")
	CodeStoredSessionInvalid       = define("stored_session_invalid", OutcomeFailed, WhoPerson, "Your saved connection is damaged on our side.", "Connect to the server again. If it keeps happening, contact Speakeasy support.")
	CodeSignInRevokedByAdmin       = define("sign_in_revoked_by_admin", OutcomeBlocked, WhoAdmin, "Your admin ended this sign-in.", "Ask your admin if you still need access.")
	CodeStoredSignInUnreadable     = define("stored_sign_in_unreadable", OutcomeFailed, WhoPerson, "Your saved sign-in for this server can't be used anymore.", "Reconnect to fix it.")

	// Token requests from workloads and assistants.
	CodeUpstreamCredentialDenied    = define("upstream_credential_denied", OutcomeBlocked, WhoAdmin, "This identity is not allowed to use this server's sign-in for the service.", "Ask for access to that sign-in.")
	CodeUpstreamCredentialNotChosen = define("upstream_credential_not_chosen", OutcomeFailed, WhoAdmin, "This server has more than one sign-in for the service, and none was chosen.", "Choose which sign-in this identity uses for the server.")
	CodeSignInMethodNotAccepted     = define("sign_in_method_not_accepted", OutcomeFailed, WhoApp, "This server does not accept this kind of sign-in.", "Connect to a server that accepts it, or use another way to sign in.")
	CodeCredentialChoiceInvalid     = define("credential_choice_invalid", OutcomeFailed, WhoApp, "The app's sign-in choice does not fit this server.", "Update the app, or report the problem to its makers.")

	// Configured addresses Speakeasy did not dial.
	CodeAddressNotAllowed = define("address_not_allowed", OutcomeFailed, WhoAdmin, "This server or its sign-in uses a private or internal address Speakeasy can't reach.", "Use a public address, or connect the private network with a tunnel.")
	CodeAddressNotFound   = define("address_not_found", OutcomeFailed, WhoAdmin, "The address for this server or its sign-in doesn't exist.", "Check the server and sign-in addresses.")

	// Sign-in that finished after the organization stopped being served.
	CodeOrganizationNotServed = define("organization_not_served", OutcomeBlocked, WhoSpeakeasy, "Speakeasy is not serving this organization right now.", "Ask your admin to contact Speakeasy support.")

	// A 403 to a sign-in the server did not reject.
	CodeProviderForbidden = define("provider_forbidden", OutcomeBlocked, WhoAdmin, "The service refused this request.", "Ask your admin to check what this sign-in is allowed to do there.")

	// A server that answered with something other than an MCP response.
	CodeNotMCPResponse = define("not_mcp_response", OutcomeFailed, WhoAdmin, "The server answered, but not with an MCP response.", "Check the server's address. If it is right, the server needs fixing.")

	// A credential the app sent itself, which the server rejected.
	CodeCallerCredentialRejected = define("caller_credential_rejected", OutcomeFailed, WhoPerson, "The server rejected the credentials your app sent.", "Check your credentials in your app's settings for this server.")
)
