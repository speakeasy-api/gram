package mcpconnectionattempts

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
)

// touchedOnlyFixes are the admin-fixable reasons left out of adminFixes, and why. A
// new admin-fixable reason fails TestEveryAdminReasonIsDecided until it is added here
// or to adminFixes.
var touchedOnlyFixes = map[string]string{
	// Fixed on the server, gateway, auth client or issuer the attempts used.
	CodeEndpointNotAgentAddressable.String(): "the gateway's settings",
	CodeUpstreamSignInNotSetUp.String():      "the server's auth clients, which the success touches",
	CodeProviderOAuthInvalidClient.String():  "the auth client",
	CodeProviderOAuthInvalidScope.String():   "the auth client",
	CodeIssuerMismatch.String():              "the auth client or issuer",
	CodeRejectedByMember.String():            "the gateway member",
	CodeProviderForbidden.String():           "the account's permissions at the service, which the next served request shows",
	CodeSharedCredentialRejected.String():    "the server's shared credential",
	CodeStaticKeyRejected.String():           "the server's key",
	CodeConfigurationRequired.String():       "the server's sign-in setup",
	CodeInvalidTarget.String():               "the server's connection in the sign-in service",
	CodeMalformedAssertion.String():          "the server's sign-in setup",
	CodeInsufficientScope.String():           "the server's allowed permissions",
	CodeMalformedResponse.String():           "the sign-in setup",
	CodeEMAProviderRejected.String():         "the auth client",
	CodeCredentialMisconfigured.String():     "the server's connection settings",
	CodeInvalidIdentity.String():             "the issuer",
	CodeCatalogTooLarge.String():             "the server's or gateway's tools",
	CodeMemberToolsMissing.String():          "the gateway members",
	CodeAddressNotAllowed.String():           "the server's or auth client's address",
	CodeAddressNotFound.String():             "the server's or auth client's address, or its DNS outside Speakeasy",
	CodeNotMCPResponse.String():              "the server's address, or the server itself outside Speakeasy",

	// Fixed outside Speakeasy, where we see no change, so the fix stays unattributed.
	CodeAccessDenied.String():        "an assignment in the company sign-in service",
	CodeScopePolicyDenied.String():   "a policy in the company sign-in service",
	CodeTunnelUnavailable.String():   "restarting the customer's tunnel",
	CodeIneligibleIdentity.String():  "another account, which is another person",
	CodeNetworkDenied.String():       "not recorded yet; when it is, decide whether moving networks counts as a retry",
	CodeRefreshedUnverified.String(): "a connected result, never a failure to fix",

	// Fixed by changing the address the workload or agent calls, a change Speakeasy does not record.
	CodeOrganizationGatewayPeopleOnly.String(): "the address the workload or agent connects to",
}

func TestAdminFixesAreAdminReasons(t *testing.T) {
	t.Parallel()
	for reason := range adminFixes {
		meaning, ok := MeaningOf(reason)
		require.True(t, ok, reason)
		require.Equal(t, WhoAdmin, meaning.WhoFixes, reason)
		require.NotContains(t, touchedOnlyFixes, reason, "listed twice")
	}
	for reason := range touchedOnlyFixes {
		meaning, ok := MeaningOf(reason)
		require.True(t, ok, reason)
		require.Equal(t, WhoAdmin, meaning.WhoFixes, reason)
	}
}

func TestEveryAdminReasonIsDecided(t *testing.T) {
	t.Parallel()
	for reason, meaning := range catalog {
		if meaning.WhoFixes != WhoAdmin {
			continue
		}
		_, fixed := adminFixes[reason]
		_, touched := touchedOnlyFixes[reason]
		require.True(t, fixed || touched, "%s is admin-fixable: add it to adminFixes or touchedOnlyFixes", reason)
	}
}

func TestEveryAdminFixActionCountsAsAChange(t *testing.T) {
	t.Parallel()
	for reason, fix := range adminFixes {
		for _, a := range fix.changes {
			require.True(t, IsConfigChange(a.Action), "%s credits %s", reason, a.Action)
		}
	}
	for _, action := range []audit.Action{
		audit.ActionAccessChallengeResolve,
		audit.ActionKillswitchDeactivate,
		audit.ActionKillswitchExpire,
		audit.ActionOrganizationPaygActivated,
		audit.ActionWorkloadAdmissionAdmit,
	} {
		require.True(t, IsConfigChange(string(action)), action)
	}
}
