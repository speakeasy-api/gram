package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
)

func TestAudienceAdmitsAllCallers(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		audience   string
		visibility string
		want       bool
	}{
		{name: "all users on a public server", audience: string(mcpskills.AudienceAllUsers), visibility: mcpservers.VisibilityPublic, want: true},
		{name: "members default on a public server", audience: string(mcpskills.AudienceMembers), visibility: mcpservers.VisibilityPublic, want: false},
		{name: "all users on a private server", audience: string(mcpskills.AudienceAllUsers), visibility: mcpservers.VisibilityPrivate, want: false},
		{name: "all users on a disabled server", audience: string(mcpskills.AudienceAllUsers), visibility: mcpservers.VisibilityDisabled, want: false},
		{name: "unknown stored audience", audience: "everyone", visibility: mcpservers.VisibilityPublic, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, audienceAdmitsAllCallers(tc.audience, tc.visibility))
		})
	}
}

func TestCallerVerifiedForAudience(t *testing.T) {
	t.Parallel()

	require.True(t, callerVerifiedForAudience(false, false), "a server without pass-through OAuth admits callers on its own terms")
	require.True(t, callerVerifiedForAudience(false, true))
	require.True(t, callerVerifiedForAudience(true, true), "a validated Speakeasy credential is enough")
	require.False(t, callerVerifiedForAudience(true, false), "an unvalidated pass-through token is not")
}
