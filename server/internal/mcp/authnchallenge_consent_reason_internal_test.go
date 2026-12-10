package mcp

import (
	"bytes"
	"fmt"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

// The first cause that applies explains an expired card; a sentence never
// names a cause the stored state does not show.
func TestExpiredReasonPrecedence(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }

	for _, tc := range []struct {
		name  string
		state remotesessions.RemoteSessionState
		want  string
	}{
		{name: "unreadable wins", state: remotesessions.RemoteSessionState{SignInUnreadable: true, EndedReason: remotesessions.EndedReasonRenewalRefused, EndedAt: at(-time.Hour)},
			want: "Speakeasy can no longer use your saved sign-in to Notes."},
		{name: "renewal refused", state: remotesessions.RemoteSessionState{EndedReason: remotesessions.EndedReasonRenewalRefused, EndedAt: at(-30 * time.Hour), AuthorizationExpiresAt: at(-time.Hour)},
			want: "Notes stopped renewing this connection on 8 Dec."},
		{name: "registration rejected", state: remotesessions.RemoteSessionState{EndedReason: remotesessions.EndedReasonRegistrationRejected, EndedAt: at(-time.Hour)},
			want: "Notes stopped accepting this connection on 9 Dec."},
		{name: "nothing recorded on the grant reads neutral", state: remotesessions.RemoteSessionState{HasRefreshToken: true, AccessExpiresAt: at(-time.Hour)},
			want: "Its sign-in ended and can't be renewed."},
		{name: "no refresh token: an earlier access expiry outranks a later deadline", state: remotesessions.RemoteSessionState{AccessExpiresAt: at(-30 * time.Hour), AuthorizationExpiresAt: at(-time.Hour)},
			want: "Its sign-in ended on 8 Dec and can't be renewed."},
		{name: "access not lapsed reads undated", state: remotesessions.RemoteSessionState{AccessExpiresAt: at(time.Hour)},
			want: "Its sign-in ended and can't be renewed."},
		{name: "no maximum duration is never a reason", state: remotesessions.RemoteSessionState{MaxEndsAt: at(-time.Hour), MaxDuration: 0},
			want: "Its sign-in ended and can't be renewed."},
		{name: "refresh deadline outranks a later access expiry", state: remotesessions.RemoteSessionState{HasRefreshToken: true, RefreshExpiresAt: at(-30 * time.Hour), AccessExpiresAt: at(-time.Hour)},
			want: "This connection could be renewed until 8 Dec."},
		{name: "a removal reason reads from deadlines", state: remotesessions.RemoteSessionState{EndedReason: remotesessions.EndedReasonSignInEnded, EndedAt: at(-time.Hour), AccessExpiresAt: at(-2 * time.Hour)},
			want: "Its sign-in ended on 9 Dec and can't be renewed."},
		{name: "authorization deadline", state: remotesessions.RemoteSessionState{HasRefreshToken: true, AuthorizationExpiresAt: at(-time.Hour), AccessExpiresAt: at(-2 * time.Hour)},
			want: "Notes set this connection to end on 9 Dec."},
		{name: "maximum duration", state: remotesessions.RemoteSessionState{MaxEndsAt: at(-48 * time.Hour), MaxDuration: 7 * 24 * time.Hour},
			want: "Connections to Notes last 1 week. Yours ended on 7 Dec."},
		{name: "idle limit", state: remotesessions.RemoteSessionState{IdleEndsAt: at(-time.Hour), IdleLimit: 3 * 24 * time.Hour},
			want: "It wasn't used for 3 days, so it ended on 9 Dec."},
		{name: "earliest deadline wins", state: remotesessions.RemoteSessionState{AuthorizationExpiresAt: at(-time.Hour), IdleEndsAt: at(-26 * time.Hour), IdleLimit: 2 * time.Hour},
			want: "It wasn't used for 2 hours, so it ended on 8 Dec."},
		{name: "tie goes to the authorization", state: remotesessions.RemoteSessionState{AuthorizationExpiresAt: at(-time.Hour), IdleEndsAt: at(-time.Hour), IdleLimit: time.Hour},
			want: "Notes set this connection to end on 9 Dec."},
		{name: "refresh deadline", state: remotesessions.RemoteSessionState{HasRefreshToken: true, RefreshExpiresAt: at(-30 * time.Hour), AccessExpiresAt: at(-2 * time.Hour)},
			want: "This connection could be renewed until 8 Dec."},
		{name: "refresh deadline without a refresh token", state: remotesessions.RemoteSessionState{RefreshExpiresAt: at(-30 * time.Hour), AccessExpiresAt: at(-2 * time.Hour)},
			want: "Its sign-in ended on 9 Dec and can't be renewed."},
		{name: "future deadlines don't count", state: remotesessions.RemoteSessionState{AuthorizationExpiresAt: at(time.Hour), AccessExpiresAt: at(-2 * time.Hour)},
			want: "Its sign-in ended on 9 Dec and can't be renewed."},
		{name: "another year shows the year", state: remotesessions.RemoteSessionState{AccessExpiresAt: at(-400 * 24 * time.Hour)},
			want: "Its sign-in ended on 4 Nov 2025 and can't be renewed."},
		{name: "a deadline between renewal and access expiry stopped it", state: remotesessions.RemoteSessionState{HasRefreshToken: true, RefreshExpiresAt: at(-72 * time.Hour), AuthorizationExpiresAt: at(-48 * time.Hour), AccessExpiresAt: at(-24 * time.Hour)},
			want: "Notes set this connection to end on 7 Dec."},
		{name: "an idle limit between renewal and access expiry stopped it", state: remotesessions.RemoteSessionState{HasRefreshToken: true, RefreshExpiresAt: at(-72 * time.Hour), IdleEndsAt: at(-48 * time.Hour), IdleLimit: time.Hour, AccessExpiresAt: at(-24 * time.Hour)},
			want: "It wasn't used for 1 hour, so it ended on 7 Dec."},
		{name: "tokens ran out after renewal ended", state: remotesessions.RemoteSessionState{HasRefreshToken: true, RefreshExpiresAt: at(-72 * time.Hour), AccessExpiresAt: at(-24 * time.Hour), AuthorizationExpiresAt: at(-2 * time.Hour)},
			want: "This connection could be renewed until 6 Dec."},
		{name: "nothing dated", state: remotesessions.RemoteSessionState{},
			want: "Its sign-in ended and can't be renewed."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, plain(expiredReason(now, "Notes", tc.state)))
		})
	}
}

func TestUnroutableAndEndedReasons(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	require.Equal(t, "Your sign-in to Notes doesn't cover this server.", unroutableReason("Notes"))
	require.Equal(t, "Your last connection ended on 8\u00a0Dec.", endedReason(now, remotesessions.EndedConnection{At: now.Add(-24 * time.Hour)}))
	// The day is UTC's.
	require.Equal(t, "Your last connection ended on 9\u00a0Dec.", endedReason(now, remotesessions.EndedConnection{At: time.Date(2026, 12, 9, 1, 0, 0, 0, time.FixedZone("west", -8*3600))}))
}

// A single-service gateway row borrows its card's status word and sentence;
// a row with several services, or one whose listing set another status, doesn't.
func TestGatewayRowReason(t *testing.T) {
	t.Parallel()

	expired := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Expired: true, Reason: ("Notes stopped renewing this connection.")}
	rejected := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Connected: true, Rejected: true, ValidatedAgo: "5 minutes ago"}
	unroutable := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Unroutable: true, Reason: ("Your sign-in to Notes doesn't cover this server.")}
	ended := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Reason: ("Your last connection ended on 8 Dec.")}
	unroutableRejected := unroutable
	unroutableRejected.Rejected = true
	inactive := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Connected: true, Inactive: true}
	identity := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Connected: true, IdentityReconnect: true}

	for _, tc := range []struct {
		name   string
		server gatewayServer
		label  string
		reason string
	}{
		{name: "expired", server: gatewayServer{Status: gatewayServerReconnect, card: &expired}, label: "Expired", reason: "Notes stopped renewing this connection."},
		{name: "refused", server: gatewayServer{Name: "Docs Server", Status: gatewayServerReconnect, card: &rejected}, label: "Refused", reason: ""},
		{name: "unroutable and refused", server: gatewayServer{Name: "Docs Server", Status: gatewayServerReconnect, card: &unroutableRejected}, label: "Needs reconnecting", reason: "Your sign-in to Notes doesn't cover this server."},
		{name: "inactive", server: gatewayServer{Name: "Docs Server", Status: gatewayServerReconnect, card: &inactive}, label: "Needs reconnecting", reason: "Notes says this connection is no longer active."},
		{name: "account details", server: gatewayServer{Name: "Docs Server", Status: gatewayServerReconnect, card: &identity}, label: "Needs reconnecting", reason: ""},
		{name: "unroutable", server: gatewayServer{Status: gatewayServerReconnect, card: &unroutable}, label: "Needs reconnecting", reason: "Your sign-in to Notes doesn't cover this server."},
		{name: "ended", server: gatewayServer{Status: gatewayServerNotConnected, card: &ended}, label: "Not connected", reason: "Your last connection ended on 8 Dec."},
		{name: "several services", server: gatewayServer{Status: gatewayServerReconnect, card: nil}, label: "Needs reconnecting", reason: ""},
		{name: "listing set another status", server: gatewayServer{Status: gatewayServerReconnect, card: &ended}, label: "Needs reconnecting", reason: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.label, tc.server.StatusLabel())
			require.Equal(t, tc.reason, tc.server.Reason())
		})
	}
}

// The hint under a disabled Give access never points at a Connect that can't work.
func TestConnectHintFollowsTheCards(t *testing.T) {
	t.Parallel()

	open := remoteSessionCard{ClientID: "open", IssuerDisplay: "Notes"}
	blocked := remoteSessionCard{ClientID: "blocked", IssuerDisplay: "Docs", ConnectBlock: connectBlocked{blocked: true, Why: connectBlockNoAccess}}
	for _, tc := range []struct {
		name  string
		cards []remoteSessionCard
		want  string
	}{
		{name: "a card can connect", cards: []remoteSessionCard{open, blocked}, want: "Connect or reconnect a service above to give access."},
		{name: "the only card is blocked", cards: []remoteSessionCard{blocked}, want: "You can't give access yet."},
		{name: "every card is blocked", cards: []remoteSessionCard{blocked, blocked}, want: "You can't give access yet."},
		{name: "blocked beside a connected card", cards: []remoteSessionCard{blocked, {ClientID: "live", IssuerDisplay: "Mail", Connected: true}}, want: "You can't give access yet."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := consentTemplateData{
				ClientName: "Client", MCPSlug: "example", MCPRouteBase: mcproute.MCP, State: "state", CSRFToken: "csrf",
				RemoteSessionCards: tc.cards, ShowToolsIsland: true,
			}
			var page bytes.Buffer
			require.NoError(t, consentTemplate.Execute(&page, data))
			text := html.UnescapeString(strings.Join(strings.Fields(page.String()), " "))
			require.Contains(t, text, tc.want)
			require.NotContains(t, text, "says why")
			// The tool panel reads the same rule as the hint.
			blocked := tc.want == "You can't give access yet."
			require.Equal(t, blocked, data.NoCardCanConnect())
			require.Contains(t, page.String(), fmt.Sprintf(`data-no-card-can-connect="%t"`, blocked))
		})
	}
}

// A reason renders once, as one escaped string, with its date already written.
func TestCardReasonRendersItsDate(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	card := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes <b>", Expired: true, Reason: expiredReason(now, "Notes <b>", remotesessions.RemoteSessionState{EndedReason: remotesessions.EndedReasonRenewalRefused, EndedAt: &now})}
	var page bytes.Buffer
	require.NoError(t, consentTemplate.Execute(&page, consentTemplateData{
		ClientName: "Client", MCPSlug: "example", MCPRouteBase: mcproute.MCP, State: "state", CSRFToken: "csrf",
		RemoteSessionCards: []remoteSessionCard{card},
	}))
	require.Contains(t, page.String(), "<span class=\"text-xs text-muted-foreground break-words\" data-card-reason>Notes &lt;b&gt; stopped renewing this connection on 9\u00a0Dec.</span>")
	require.Contains(t, page.String(), `<span class="text-xs text-default-warning">Expired</span>`)
	require.NotContains(t, page.String(), "<time")
}

// plain reads a reason's no-break spaces as spaces.
func plain(text string) string { return strings.ReplaceAll(text, "\u00a0", " ") }

// A gateway row renders its card's sentence, hidden with the row's other lines
// while the person has hidden the server.
func TestGatewayRowRendersItsReason(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	card := remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Expired: true, Reason: "Notes stopped renewing this connection on " + reasonDate(now, now.Add(-time.Hour)) + "."}
	for _, hidden := range []bool{false, true} {
		var page bytes.Buffer
		row := gatewayServerRow{gatewayServer: gatewayServer{Slug: "notes", Name: "Notes Server", Status: gatewayServerReconnect, Hidden: hidden, cardIDs: []string{"a"}, card: &card}, ConsentPath: "/mcp/gw/connect", State: "state", CSRFToken: "csrf"}
		require.NoError(t, consentTemplate.ExecuteTemplate(&page, "gatewayServerRow", row))
		html := page.String()
		require.Contains(t, html, `>Expired</span`)
		attrs := `class="text-xs text-muted-foreground break-words" data-card-reason >`
		if hidden {
			attrs = `class="text-xs text-muted-foreground break-words" data-card-reason hidden>`
		}
		require.Contains(t, html, `<span `+attrs+"Notes stopped renewing this connection on 9\u00a0Dec.</span>", hidden)
	}
}

// A card blocked by setup an administrator must fix keeps what happened to the
// old connection, then says what stops a new one; its row keeps the sentence.
func TestSetupBlockKeepsTheHistory(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		card   remoteSessionCard
		status string
	}{
		{name: "expired", card: remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Expired: true, Reason: "Notes stopped renewing this connection.", signsInToTwoResources: true}, status: ">Expired</span>"},
		{name: "removed", card: remoteSessionCard{ClientID: "a", IssuerDisplay: "Notes", Reason: "Your last connection ended on 8 Dec.", cannotStartSignIn: true}, status: ">Not connected</span"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			card := tc.card
			card.ConnectBlock = connectBlock(card, nil, openConsentAccess)
			require.True(t, card.ConnectBlock.Blocked())
			var page bytes.Buffer
			require.NoError(t, consentTemplate.Execute(&page, consentTemplateData{
				ClientName: "Client", MCPSlug: "example", MCPRouteBase: mcproute.MCP, State: "state", CSRFToken: "csrf",
				RemoteSessionCards: []remoteSessionCard{card},
			}))
			out := page.String()
			require.Contains(t, out, tc.status)
			require.Contains(t, out, "data-card-reason>"+card.Reason+"</span>")
			require.Contains(t, out, "data-connect-block-reason>This service&#39;s sign-in isn&#39;t set up yet.</span>")
			require.NotContains(t, out, "data-connect-block-status")
			require.Regexp(t, `value="connect"[^>]*disabled`, strings.Join(strings.Fields(out), " "))

			row := gatewayServerRow{gatewayServer: gatewayServer{Slug: "notes", Name: "Notes Server", Status: cardStatus(card), cardIDs: []string{"a"}, card: &card}, ConnectBlock: card.ConnectBlock}
			require.Equal(t, card.Reason, row.Reason())
		})
	}
	// Never connected: the block alone explains the card.
	fresh := remoteSessionCard{ClientID: "b", IssuerDisplay: "Docs", cannotStartSignIn: true}
	fresh.ConnectBlock = connectBlock(fresh, nil, openConsentAccess)
	var page bytes.Buffer
	require.NoError(t, consentTemplate.Execute(&page, consentTemplateData{
		ClientName: "Client", MCPSlug: "example", MCPRouteBase: mcproute.MCP, State: "state", CSRFToken: "csrf",
		RemoteSessionCards: []remoteSessionCard{fresh},
	}))
	require.Contains(t, page.String(), "data-connect-block-status>Can&#39;t connect</span>")
	// Setup only an administrator can fix leaves nothing to connect: the tool panel asks for nothing.
	require.True(t, consentTemplateData{RemoteSessionCards: []remoteSessionCard{fresh}}.NoCardCanConnect())
}

// Limits read exactly: whole hours and minutes by name, anything else to the second.
func TestReasonLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		limit time.Duration
		want  string
	}{
		{limit: time.Hour, want: "1 hour"},
		{limit: 7 * 24 * time.Hour, want: "1 week"},
		{limit: 90 * time.Minute, want: "90 minutes"},
		{limit: 3601 * time.Second, want: "1 hour 1 second"},
		{limit: time.Hour + 61*time.Second, want: "1 hour 1 minute 1 second"},
	} {
		require.Equal(t, tc.want, reasonLimit(tc.limit), tc.limit)
	}
}

// Capture re-reads only cards whose grant it could have ended: a member already
// expired before capture needs no post-capture card read at all.
func TestCaptureRereadsOnlyCardsItCouldHaveEnded(t *testing.T) {
	t.Parallel()

	expiredID, liveID, otherID := uuid.New(), uuid.New(), uuid.New()
	view := &gatewayConsentView{
		cards: []remoteSessionCard{
			{ClientID: expiredID.String(), Expired: true},
			{ClientID: liveID.String(), Connected: true},
			{ClientID: otherID.String(), Connected: true},
		},
		Servers: []gatewayServer{
			{Slug: "expired", cardIDs: []string{expiredID.String()}},
			{Slug: "live", cardIDs: []string{liveID.String()}},
			{Slug: "other", cardIDs: []string{otherID.String()}},
		},
	}
	require.Empty(t, view.cardsCaptureMayHaveEnded([]consentMemberOutcome{{Slug: "expired", Status: gatewayServerReconnect}, {Slug: "other", Status: gatewayServerConnected}}),
		"a known reconnect needs no post-capture card reads")
	require.Equal(t, []uuid.UUID{liveID}, view.cardsCaptureMayHaveEnded([]consentMemberOutcome{{Slug: "expired", Status: gatewayServerReconnect}, {Slug: "live", Status: gatewayServerReconnect}}),
		"only the registration capture could have ended is re-read")
}
