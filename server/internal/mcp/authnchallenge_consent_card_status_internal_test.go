package mcp

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
)

// The tools island reloads only for a card under [data-remote-client] with
// [data-card-status]:not([data-identity-chained]); exactly the cards that
// ShowsConnected names render it.
func TestConsentCardStatusMatchesTheIsland(t *testing.T) {
	t.Parallel()

	connected := remoteSessionCard{ClientID: "client", IssuerDisplay: "Service", Connected: true, CanRefresh: true, Verified: true}
	for _, tc := range []struct {
		name string
		card func(remoteSessionCard) remoteSessionCard
		want bool
	}{
		{name: "connected", card: func(c remoteSessionCard) remoteSessionCard { return c }, want: true},
		{name: "unavailable", card: func(c remoteSessionCard) remoteSessionCard { c.Unavailable = true; return c }},
		{name: "sign-in address", card: func(c remoteSessionCard) remoteSessionCard {
			c.SignInAddress, c.signInAddressFailure = true, guardian.AddressNotAllowed
			return c
		}},
		{name: "rejected", card: func(c remoteSessionCard) remoteSessionCard { c.Rejected = true; return c }},
		{name: "inactive", card: func(c remoteSessionCard) remoteSessionCard { c.Inactive = true; return c }},
		{name: "expired", card: func(c remoteSessionCard) remoteSessionCard { c.Connected, c.Expired = false, true; return c }},
		{name: "not connected", card: func(c remoteSessionCard) remoteSessionCard { c.Connected = false; return c }},
		{name: "identity chained", card: func(c remoteSessionCard) remoteSessionCard {
			c.Connected, c.Chained, c.ChainCheck = false, true, chainCheckConnected
			return c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			card := tc.card(connected)
			require.Equal(t, tc.want, card.ShowsConnected())

			var page bytes.Buffer
			require.NoError(t, consentTemplate.Execute(&page, consentTemplateData{
				ClientName: "Client", MCPSlug: "example", MCPRouteBase: mcproute.MCP, State: "state", CSRFToken: "csrf",
				RemoteSessionCards: []remoteSessionCard{card},
			}))
			html := page.String()
			require.Contains(t, html, `data-remote-client="client"`)
			// The island adjusts the page's count by this card's own contribution.
			require.Contains(t, html, fmt.Sprintf(`data-card-counted="%t"`, card.CountsConnected()))
			statuses := strings.Count(html, "data-card-status")
			chained := strings.Count(html, "data-card-status data-identity-chained")
			if tc.want {
				require.Equal(t, 1, statuses-chained, "the island finds the connected status line")
			} else {
				require.Zero(t, statuses-chained, "the island finds no connected status line")
			}
		})
	}
}
