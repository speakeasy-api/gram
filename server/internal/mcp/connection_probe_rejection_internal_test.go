package mcp

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
)

// The check after sign-in names whether the server refused the credential or the account's permission.
func TestRecordRemoteSessionVerdict_NamesHowTheServerRefused(t *testing.T) {
	t.Parallel()

	for _, rejection := range []string{"unauthorized", "invalid_token", "forbidden", "insufficient_scope"} {
		t.Run(rejection, func(t *testing.T) {
			t.Parallel()
			rec := mcpconnectionattemptstest.New(t)
			service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
			service.recordRemoteSessionVerdict(t.Context(), mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), remotesessions.Client{}, validationTarget{}, uuid.New(),
				remotesessions.ValidationOutcomeRejectedByMember, probeFailure{rejection: rejection}, remotesessionmetrics.ValidationTriggerVerify)
			require.Equal(t, "verify:"+rejection, rec.RequireStep(mcpconnectionattempts.StepProviderSignIn, mcpconnectionattempts.CodeRejectedByMember).SubReason)
		})
	}
}

// A refusal names the credential only when the final request still carried it.
func TestProbeRejection_NeedsTheCredentialSent(t *testing.T) {
	t.Parallel()

	refused := func(status int, answer memberRejection) *memberRoundTripper {
		return &memberRoundTripper{memberAttempt: &memberAttempt{rejected: status, rejectedAnswer: answer}}
	}
	require.Equal(t, "forbidden", probeRejection(refused(http.StatusForbidden, memberRejection{authorizationSent: true})))
	require.Equal(t, "unauthorized", probeRejection(refused(http.StatusUnauthorized, memberRejection{configuredSent: true})))
	require.Empty(t, probeRejection(refused(http.StatusUnauthorized, memberRejection{})), "a redirect stripped the credential")
}
