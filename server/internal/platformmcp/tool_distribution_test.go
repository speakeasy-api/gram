package platformmcp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A committed membership does not mean anyone received anything: publishing can
// fail independently. The instructions tell the model not to narrate
// publication_state on its own, so that divergence reaches the administrator as
// silence unless this message carries it.
func TestDistributionOutcomeMessageOnlyPromisesDeliveryOncePublished(t *testing.T) {
	t.Parallel()

	added := distributionOutcomeMessage(outcome("Docs", "Support", publicationStateCurrent, false))
	require.Contains(t, added, "the people it is shared with will get it")

	pending := distributionOutcomeMessage(outcome("Docs", "Support", publicationStatePending, false))
	require.Contains(t, pending, "has not finished updating yet")
	require.NotContains(t, pending, "will get it")

	// repair_required cannot tell a first distribution from an update to one
	// already out there, so it reports the change as unlanded rather than
	// claiming nobody has the MCP server.
	failed := distributionOutcomeMessage(outcome("Docs", "Support", publicationStateRepairRequired, false))
	require.Contains(t, failed, "may not have reached them yet")
	require.Contains(t, failed, "Call this again to retry the publish")
	require.NotContains(t, failed, "will get it")

	for _, message := range []string{added, pending, failed} {
		require.Contains(t, message, `The MCP server "Docs"`)
	}
}

// The administrator may have added several servers in one chat, so every
// outcome says which server it is about.
func TestDistributionOutcomeMessageNamesTheServer(t *testing.T) {
	t.Parallel()

	require.Contains(t, distributionOutcomeMessage(outcome("Cloudflare Docs", "Support", publicationStateCurrent, false)), "The MCP server \"Cloudflare Docs\" is now part of the Support plugin")
	require.Contains(t, distributionOutcomeMessage(outcome("", "Support", publicationStateCurrent, false)), "This MCP server is now part of the Support plugin")
}

func outcome(server, plugin, publicationState string, awaitingManualSync bool) Distribution {
	return Distribution{
		AttachmentLive: true, PublicationState: publicationState, Plugin: plugin,
		ShadowMCP: nil, MCPServer: server, AwaitingManualSync: awaitingManualSync,
	}
}

// A plugin whose auto sync is off keeps what it was last published with
// through the publish this flow runs, so even a publish that succeeded leaves
// the change waiting for a manual sync, and the message says how to send it.
func TestDistributionOutcomeMessageWaitsForAManualSyncWhenAutoSyncIsOff(t *testing.T) {
	t.Parallel()

	for _, state := range []string{publicationStateCurrent, publicationStatePending, publicationStateRepairRequired} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			added := distributionOutcomeMessage(outcome("Docs", "Support", state, true))
			require.Contains(t, added, "that plugin's auto sync is off, so the people it is shared with get it only after its project is synced by hand")
			require.Contains(t, added, "republish_plugin")
			require.NotContains(t, added, "will get it")
		})
	}
}
