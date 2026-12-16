package mcp

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// agentAdmissionRejection tells a refused agent from an admission check that could not run.
func agentAdmissionRejection(err error) string {
	if errors.Is(err, errAgentOwnerCannotConnect) {
		return issuerGateReasonAgentOwnerCannotConnect
	}
	if errors.Is(err, runtimepolicy.ErrPrincipalNotAdmitted) {
		return "agent_not_admitted"
	}
	if errors.Is(err, errCredentialRejected) {
		return "agent_credential_invalid"
	}
	if shareable, ok := errors.AsType[*oops.ShareableError](err); ok {
		if shareable.Code == oops.CodeUnauthorized {
			return "agent_admission_misconfigured"
		}
		if shareable.Code == oops.CodeForbidden {
			return "agent_admission_denied"
		}
	}
	return "agent_admission_unavailable"
}

// agentRefusalDescription tells the client why an agent's authorization was
// refused, naming the owner when the owner's missing access is the cause.
func agentRefusalDescription(reason string) string {
	if reason == issuerGateReasonAgentOwnerCannotConnect {
		return AgentOwnerCannotConnectMessage
	}
	return "agent authorization is no longer valid; reauthorize"
}

// signInRevokedByAdmin: an admin or the directory revoked the sign-in behind a refresh.
const signInRevokedByAdmin = "sign_in_revoked_by_admin"

// signInRevokedReason names a refused sign-in by who revoked it; a bare fence does not say who.
func signInRevokedReason(revokeReason pgtype.Text) string {
	switch signins.RevokeReason(revokeReason.String) {
	case signins.RevokeReasonAdmin, signins.RevokeReasonDeprovisioned:
		return signInRevokedByAdmin
	case signins.RevokeReasonSignOut, signins.RevokeReasonSignOutEverywhere:
		return "sign_in_revoked"
	default:
		return "sign_in_revoked"
	}
}

// upstreamRefreshCheck is what refresh learned about a session's upstream; values name the row's reason.
type upstreamRefreshCheck string

const (
	// upstreamRefreshServed: the upstream is usable, or the session needs none.
	upstreamRefreshServed upstreamRefreshCheck = ""

	// upstreamRefreshUnverified: identity chaining's setup kept it from confirming the upstream.
	upstreamRefreshUnverified upstreamRefreshCheck = "refreshed_unverified"

	// upstreamRefreshCheckFailed: our own read failed, so the refresh proceeds unjudged.
	upstreamRefreshCheckFailed upstreamRefreshCheck = "upstream_check_failed"

	// upstreamRefreshReconnect: the person has to reconnect the upstream.
	upstreamRefreshReconnect upstreamRefreshCheck = "upstream_reconnect_required"

	// upstreamRefreshEMARefused: the provider refused managed sign-in for good.
	upstreamRefreshEMARefused upstreamRefreshCheck = "upstream_ema_refused"

	// upstreamRefreshMisconfigured: the server's connection setup is broken, which reconnecting can't fix.
	upstreamRefreshMisconfigured upstreamRefreshCheck = "credential_misconfigured"
)

// upstreamRefreshVerdict is a refresh check and the cause behind a refusal.
type upstreamRefreshVerdict struct {
	check upstreamRefreshCheck
	cause string

	// client is the connection a reconnect is for, uuid.Nil when no one connection decided it.
	client uuid.UUID
}

// connection names the reconnect's connection on its row, when one decided it.
func (v upstreamRefreshVerdict) connection() []mcpconnectionattempts.Option {
	if v.client == uuid.Nil {
		return nil
	}
	return []mcpconnectionattempts.Option{mcpconnectionattempts.RemoteSessionClient(v.client)}
}

func (v upstreamRefreshVerdict) reconnect() bool {
	return v.check.reconnect()
}

// unconfirmedRefreshCheck blames the setup only for a reason the setup causes; an outage is no one's to fix.
func unconfirmedRefreshCheck(reason identitychaining.Reason) upstreamRefreshCheck {
	switch reason {
	case identitychaining.ReasonConfigurationRequired, identitychaining.ReasonStaleConfiguration, identitychaining.ReasonBindingNotReady,
		identitychaining.ReasonInvalidTarget, identitychaining.ReasonScopePolicyDenied, identitychaining.ReasonAccessDenied, identitychaining.ReasonInvalidClient,
		identitychaining.ReasonMalformedAssertion, identitychaining.ReasonInsufficientScope, identitychaining.ReasonIneligibleIdentity:
		return upstreamRefreshUnverified
	default:
		return upstreamRefreshCheckFailed
	}
}

// upstreamRefreshOf is a reconnect for cause, or a served refresh.
func upstreamRefreshOf(reconnect bool, cause string) upstreamRefreshVerdict {
	if reconnect {
		return upstreamRefreshVerdict{check: upstreamRefreshReconnect, cause: cause, client: uuid.Nil}
	}
	return upstreamRefreshVerdict{check: upstreamRefreshServed, cause: "", client: uuid.Nil}
}

// upstreamReconnectOf is the stored-state reconnect r for the check cause names, or a served refresh.
// A grant its provider refused to renew is the cause instead, so the row says the sign-in reached its end.
func upstreamReconnectOf(r remotesessions.Reconnect, cause string) upstreamRefreshVerdict {
	verdict := upstreamRefreshOf(r.Needed, cause)
	if !r.Needed {
		return verdict
	}
	if r.RenewalRefused {
		verdict.cause = mcpconnectionattempts.CauseRenewalRefused
	}
	verdict.client = r.ClientID
	return verdict
}

func (c upstreamRefreshCheck) reconnect() bool {
	return c == upstreamRefreshReconnect || c == upstreamRefreshEMARefused || c == upstreamRefreshMisconfigured
}

// refuseInboundRefresh records a refusal only after its response was delivered. Its sub-reason is cause, or reason when cause is empty.
func refuseInboundRefresh(ctx context.Context, tracker *mcpconnectionattempts.Tracker, r *http.Request, writeErr error, reason, cause string, subject *urn.SessionSubject, opts ...mcpconnectionattempts.Option) error {
	if writeErr != nil {
		tracker.Continue()
		return writeErr
	}
	code, ok := inboundRefreshHappened(reason)
	// A company sign-in check whose cause a new sign-in can't clear is recorded as who can.
	if code == mcpconnectionattempts.CodeUpstreamReconnectRequired {
		if named := chainingReauthenticationHappened(cause); named != mcpconnectionattempts.CodeReauthenticationRequired {
			code = named
		}
	}
	if !ok {
		tracker.Continue()
		return nil
	}
	tracker.Refuse(ctx, code, append([]mcpconnectionattempts.Option{mcpconnectionattempts.Cause(cmp.Or(cause, reason)), mcpconnectionattempts.Subject(subject), mcpconnectionattempts.FromRequest(r)}, opts...)...)
	return nil
}

// refreshUserDisabled is the refusal reason for a refresh by, or on behalf of,
// a user staff blocked from the platform.
const refreshUserDisabled = "user_disabled"

// inboundRefreshHappened leaves out a request with no token to judge; an unknown reason is ours.
func inboundRefreshHappened(reason string) (mcpconnectionattempts.Code, bool) {
	switch reason {
	case "refresh_token_resource_mismatch", "resource_mismatch":
		return mcpconnectionattempts.CodeResourceMismatch, true
	case "refresh_token_unknown_or_already_used":
		return mcpconnectionattempts.CodeRefreshTokenUnknownOrAlreadyUsed, true
	case "refresh_token_client_mismatch":
		return mcpconnectionattempts.CodeRefreshTokenUsedByOtherApp, true
	case "refresh_token_expired", refreshSessionInactivityExpired:
		// The detail keeps which limit ended the sign-in.
		return mcpconnectionattempts.CodeRefreshTokenExpired, true
	case "sign_in_revoked":
		return mcpconnectionattempts.CodeSignInRevoked, true
	case signInRevokedByAdmin:
		return mcpconnectionattempts.CodeSignInRevokedByAdmin, true
	case "refresh_token_revoked", "refresh_token_replay_rejected", "tool_selection_resource_mismatch":
		return mcpconnectionattempts.CodeRefreshTokenRevoked, true
	case "agent_credential_invalid":
		return mcpconnectionattempts.CodeConnectionChanged, true
	case "tool_selection_malformed", "refresh_token_replay_session_mismatch":
		return mcpconnectionattempts.CodeStoredSessionInvalid, true
	case "agent_not_admitted":
		return mcpconnectionattempts.CodeSubjectNotAdmitted, true
	case "agent_admission_misconfigured":
		return mcpconnectionattempts.CodeCredentialMisconfigured, true
	case "agent_admission_denied", issuerGateReasonAgentOwnerCannotConnect:
		return mcpconnectionattempts.CodeNoServerAccess, true
	case refreshUserDisabled:
		// Recorded like an unknown token, so nothing shows the user is blocked.
		return mcpconnectionattempts.CodeRefreshTokenUnknownOrAlreadyUsed, true
	case string(upstreamRefreshReconnect):
		return mcpconnectionattempts.CodeUpstreamReconnectRequired, true
	case string(upstreamRefreshEMARefused):
		return mcpconnectionattempts.CodeUpstreamEMARefused, true
	case string(upstreamRefreshMisconfigured):
		return mcpconnectionattempts.CodeCredentialMisconfigured, true
	case "invalid_request":
		var none mcpconnectionattempts.Code
		return none, false
	default:
		return mcpconnectionattempts.CodeInternalError, true
	}
}
