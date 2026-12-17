package platformmcp

import (
	"context"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

// Change requests live on the skill's Changes tab. /versions only redirects
// old version links to the Content tab, so the card must not link there.
func TestProposeSkillChangeCardLinksToChangeRequests(t *testing.T) {
	t.Parallel()
	dashboard, err := url.Parse("https://app.example.test")
	require.NoError(t, err)
	links := cardLinks{dashboardURL: dashboard, serverURL: nil, projectSlug: func(context.Context, string) string { return "" }}
	spec, ok := cardTools["propose_skill_change"]
	require.True(t, ok)
	input := ProposeSkillChangeToolInput{ProjectSlug: "default", SkillID: "skill-id", Title: "Add a rollback step", Content: "---\nname: deploy\n---\n"}
	output := SkillChangeProposal{ProjectSlug: "default", SkillID: "skill-id", ChangeRequestID: "change-id", Title: input.Title, Status: "open"}

	card, ok := genericCard(linkContext("example-org"), links, "Propose a Change to a Skill", spec, nil, output, input)
	require.True(t, ok)
	require.NotNil(t, card.Action)
	require.Equal(t, "https://app.example.test/example-org/projects/default/skills/skill-id/changes", card.Action.URL)
	require.Equal(t, "Open change requests", card.Action.Label)
}
