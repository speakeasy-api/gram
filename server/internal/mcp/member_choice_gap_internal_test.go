package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
)

// A gap other than a missing choice keeps its message and links nothing; the
// gateway tests cover a missing choice, which reads the server's setup.
func TestMemberChoiceGapLinksNothingForOtherGaps(t *testing.T) {
	t.Parallel()
	s := &Service{}
	const link = "https://example.test/mcp/gw/connect/first-party?server=member"

	for _, reason := range []string{authClientReasonClientDisabled, authClientReasonClientDeleted, authClientReasonNotPermitted, authClientReasonSetup, authClientReasonAmbiguous} {
		member := metaMember{slug: "member"}
		s.applyMemberAuthClient(t.Context(), "org", &member, gapResolution(reason), nil)
		unlinked := withMemberConnectLink(member.upstreamUnavailable, member, link)
		require.NotContains(t, unlinked.Error(), link, reason)
		require.Equal(t, "This server's authentication needs setup or a new sign-in.", unlinked.Error(), reason)
	}
}

func TestMemberChoiceGapRequiresInAppReauthorizationWithoutBoundLink(t *testing.T) {
	t.Parallel()
	s := &Service{}
	ctx := t.Context()
	base := memberCredentialError{&metaMemberError{message: "This server's authentication needs setup or a new sign-in."}}
	err := memberChoiceGapError{base}
	member := metaMember{slug: "member", upstreamUnavailable: err}
	const memberOnlyURL = "https://example.test/gateway/connect/first-party?server=member"
	for _, kind := range []gatewayCallerKind{gatewayCallerPerson, gatewayCallerAgent, gatewayCallerWorkload} {
		t.Run(kind.String(), func(t *testing.T) {
			t.Parallel()
			gate := &metaGateContext{caller: gatewayCaller{kind: kind}, connectRoot: "https://example.test/gateway"}
			require.Equal(t, err, withMemberConnectLink(err, member, memberOnlyURL))
			call := s.callFailureMessage(ctx, nil, gate, member, err)
			describe := s.memberFailureMessage(ctx, nil, gate, member, err)
			row, ok := s.memberChoiceStatus(ctx, gate, member, err)
			require.Equal(t, call, describe)
			if kind != gatewayCallerPerson {
				require.False(t, ok)
				require.Equal(t, base.Error(), call)
				return
			}
			require.True(t, ok)
			require.Equal(t, metamcp.SignInNeedsConsent, row.Status)
			require.Empty(t, row.ConnectURL)
			require.Contains(t, row.Detail, "reauthorize")
			require.Contains(t, call, "reauthorize")
			require.NotContains(t, call, memberOnlyURL)
		})
	}
}

func TestMemberChoiceGapRecoveryTicketIsNotLogged(t *testing.T) {
	t.Parallel()
	err := memberChoiceGapError{memberCredentialError{&metaMemberError{message: "No choice."}}}
	const callerMessage = "Open https://example.test/gateway/connect/first-party?code_reconnect=ticket."
	require.Equal(t, "No choice.", memberTelemetryFailureMessage(err, callerMessage))
}
