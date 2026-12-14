package chat

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/chat"
	"github.com/speakeasy-api/gram/server/internal/demoprivacy"
)

func TestRedactDemoParticipants_KeepsOnlyParticipantsLinkedToVisibleUsers(t *testing.T) {
	t.Parallel()

	demo := demoprivacy.NewForTest("member-id")
	participants := []*gen.ChatParticipant{
		{Provider: "slack", ProviderUserID: "U_MEMBER", ProviderTeamID: new("T1"), UserID: new("member-id"), DisplayName: new("Member")},
		{Provider: "slack", ProviderUserID: "U_VISITOR", ProviderTeamID: new("T1"), UserID: new("visitor-id"), DisplayName: new("Visitor")},
		{Provider: "slack", ProviderUserID: "U_UNLINKED", ProviderTeamID: new("T1"), UserID: nil, DisplayName: new("Unlinked")},
	}
	redactDemoParticipants(demo, participants)

	require.Equal(t, "U_MEMBER", participants[0].ProviderUserID)
	require.Equal(t, new("Member"), participants[0].DisplayName)
	for _, p := range participants[1:] {
		require.Equal(t, "slack", p.Provider)
		require.Empty(t, p.ProviderUserID)
		require.Nil(t, p.ProviderTeamID)
		require.Nil(t, p.UserID)
		require.Nil(t, p.DisplayName)
	}

	var outside *demoprivacy.Visibility
	unchanged := []*gen.ChatParticipant{{Provider: "slack", ProviderUserID: "U_UNLINKED", ProviderTeamID: nil, UserID: nil, DisplayName: new("Unlinked")}}
	redactDemoParticipants(outside, unchanged)
	require.Equal(t, "U_UNLINKED", unchanged[0].ProviderUserID)
}
