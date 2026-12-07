package mcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
)

func TestRegistrationKindOf(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		clientID string
		want     mcpmetrics.RegistrationKind
	}{
		{name: "minted client id", clientID: "client_" + uuid.NewString(), want: mcpmetrics.RegistrationKindDCR},
		{name: "any other non-url client id", clientID: "legacy-client", want: mcpmetrics.RegistrationKindDCR},
		{name: "metadata document url", clientID: "https://app.example.com/oauth/client.json", want: mcpmetrics.RegistrationKindCIMD},
		{name: "no client id", clientID: "", want: mcpmetrics.RegistrationKindFirstParty},
		{name: "dashboard inspect client", clientID: dashboardInspectClientID, want: mcpmetrics.RegistrationKindFirstParty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, registrationKindOf(tc.clientID))
		})
	}
}

// A first-party challenge is first party even when it carries a client_id.
func TestAuthnChallengeStateRegistrationKind_FirstParty(t *testing.T) {
	t.Parallel()

	state := AuthnChallengeState{FirstParty: true, ClientID: "client_" + uuid.NewString()}
	require.Equal(t, mcpmetrics.RegistrationKindFirstParty, state.registrationKind())

	state.FirstParty = false
	require.Equal(t, mcpmetrics.RegistrationKindDCR, state.registrationKind())
}
