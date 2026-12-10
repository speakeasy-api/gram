package mcp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
)

// Each refusal the consent check shows writes a row naming who refused it.
func TestChainingRefusalCode(t *testing.T) {
	t.Parallel()

	outcome := func(stage identitychaining.Stage, reason identitychaining.Reason) identitychaining.Outcome {
		return identitychaining.Outcome{Stage: stage, Reason: reason}
	}
	cases := map[string]struct {
		outcome identitychaining.Outcome
		want    mcpconnectionattempts.Code
	}{
		"company sign-in service denied": {outcome(identitychaining.StageExchange, identitychaining.ReasonAccessDenied), mcpconnectionattempts.CodeAccessDenied},
		"company sign-in scope policy":   {outcome(identitychaining.StageExchange, identitychaining.ReasonScopePolicyDenied), mcpconnectionattempts.CodeScopePolicyDenied},
		"company sign-in unknown target": {outcome(identitychaining.StageExchange, identitychaining.ReasonInvalidTarget), mcpconnectionattempts.CodeInvalidTarget},
		"company sign-in client refused": {outcome(identitychaining.StageExchange, identitychaining.ReasonInvalidClient), mcpconnectionattempts.CodeConfigurationRequired},
		"service refused the exchange":   {outcome(identitychaining.StageRedemption, identitychaining.ReasonAccessDenied), mcpconnectionattempts.CodeEMAProviderRejected},
		"issued without the scope":       {outcome(identitychaining.StageValidation, identitychaining.ReasonInsufficientScope), mcpconnectionattempts.CodeInsufficientScope},
		"saved sign-in turned down":      {outcome(identitychaining.StageExchange, identitychaining.ReasonInvalidGrant), mcpconnectionattempts.CodeReauthenticationRequired},
		"new company sign-in needed":     {outcome(identitychaining.StageAuthorization, identitychaining.ReasonReauthenticationRequired), mcpconnectionattempts.CodeReauthenticationRequired},
		"company sign-in not set up":     {outcome(identitychaining.StageSelection, identitychaining.ReasonConfigurationRequired), mcpconnectionattempts.CodeConfigurationRequired},
		"account not vouched for":        {outcome(identitychaining.StageAuthorization, identitychaining.ReasonIneligibleIdentity), mcpconnectionattempts.CodeIneligibleIdentity},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, ok := chainingRefusalCode(tc.outcome)
			require.True(t, ok)
			require.Equal(t, tc.want, code)
		})
	}
	retained := outcome(identitychaining.StageDelegation, identitychaining.ReasonConfigurationRequired)
	retained.Retained = true
	code, ok := chainingRefusalCode(retained)
	require.True(t, ok)
	require.Equal(t, mcpconnectionattempts.CodeRenewalMisconfigured, code, "a saved sign-in waiting on retries is not unset setup")
	_, ok = chainingRefusalCode(outcome(identitychaining.StageExchange, identitychaining.ReasonTransientFailure))
	require.False(t, ok, "a passing failure is not a refusal")
}

// A new sign-in is asked for only where one can help; otherwise the row names who can.
func TestChainingReauthenticationHappened(t *testing.T) {
	t.Parallel()

	for cause, want := range map[string]mcpconnectionattempts.Code{
		"session_expired":              mcpconnectionattempts.CodeReauthenticationRequired,
		"configuration_changed":        mcpconnectionattempts.CodeReauthenticationRequired,
		"not_member":                   mcpconnectionattempts.CodeNotOrgMember,
		"deprovisioned":                mcpconnectionattempts.CodeSubjectNotProvisioned,
		"organization_disabled":        mcpconnectionattempts.CodeOrganizationNotServed,
		"microsoft_tenant_not_allowed": mcpconnectionattempts.CodeIneligibleIdentity,
		"unmanaged_account":            mcpconnectionattempts.CodeUnmanagedAccount,
	} {
		require.Equal(t, want, chainingReauthenticationHappened(cause), cause)
	}
}

// An app refresh refused because company sign-in can't vouch is recorded as who can fix it.
func TestRefuseInboundRefresh_NamesWhoFixesACompanySignInCause(t *testing.T) {
	t.Parallel()

	for cause, want := range map[string]mcpconnectionattempts.Code{
		"not_member":                mcpconnectionattempts.CodeNotOrgMember,
		"session_expired":           mcpconnectionattempts.CodeUpstreamReconnectRequired,
		"hosted_registration_check": mcpconnectionattempts.CodeUpstreamReconnectRequired,
	} {
		rec := mcpconnectionattemptstest.New(t)
		tracker := rec.Recorder.Track(mcpconnectionattempts.ServerScope("org-test", uuid.New(), uuid.New(), mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepInboundToken)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/token", nil)
		require.NoError(t, refuseInboundRefresh(t.Context(), tracker, r, nil, string(upstreamRefreshReconnect), cause, nil))
		require.Equal(t, cause, rec.RequireEnded(mcpconnectionattempts.StepInboundToken, want).SubReason)
	}
}

// A refresh records the cause a new sign-in clears, whichever provider was checked first.
func TestReconnectableCause_PrefersAProviderThePersonCanReconnect(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		causes   []string
		fallback string
		want     mcpconnectionattempts.Code
		cause    string
	}{
		"speakeasy first":    {causes: []string{"sign_in_method_not_allowed", "configuration_changed"}, fallback: "sign_in_method_not_allowed", want: mcpconnectionattempts.CodeUpstreamReconnectRequired, cause: "configuration_changed"},
		"external first":     {causes: []string{"configuration_changed", "sign_in_method_not_allowed"}, fallback: "configuration_changed", want: mcpconnectionattempts.CodeUpstreamReconnectRequired, cause: "configuration_changed"},
		"speakeasy only":     {causes: []string{"sign_in_method_not_allowed"}, fallback: "sign_in_method_not_allowed", want: mcpconnectionattempts.CodeIneligibleIdentity, cause: "sign_in_method_not_allowed"},
		"none reconnectable": {causes: []string{"sign_in_method_not_allowed", "not_member"}, fallback: "sign_in_method_not_allowed", want: mcpconnectionattempts.CodeIneligibleIdentity, cause: "sign_in_method_not_allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := mcpconnectionattemptstest.New(t)
			tracker := rec.Recorder.Track(mcpconnectionattempts.ServerScope("org-test", uuid.New(), uuid.New(), mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepInboundToken)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/token", nil)
			verdict := upstreamRefreshOf(true, reconnectableCause(tc.causes, tc.fallback))
			require.NoError(t, refuseInboundRefresh(t.Context(), tracker, r, nil, string(verdict.check), verdict.cause, nil))
			require.Equal(t, tc.cause, rec.RequireEnded(mcpconnectionattempts.StepInboundToken, tc.want).SubReason)
		})
	}
}
