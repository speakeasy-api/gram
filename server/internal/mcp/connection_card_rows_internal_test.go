package mcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func expiredCard(cause remotesessions.ExpiryCause) remoteSessionCard {
	return remoteSessionCard{ClientID: uuid.NewString(), Expired: true, expiredBecause: cause, issuerURL: "https://auth.example.com", remoteSessionID: uuid.New()}
}

// Each card state records the code a person or admin acts on, and the stored fact behind it.
func TestCardHappened(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		card   remoteSessionCard
		want   mcpconnectionattempts.Happened
		detail string
	}{
		"authorization deadline":                {expiredCard(remotesessions.ExpiryAuthorizationEnded), mcpconnectionattempts.CodeNeedsSignIn, "authorization_expired"},
		"refresh deadline":                      {expiredCard(remotesessions.ExpiryRefreshExpired), mcpconnectionattempts.CodeNeedsSignIn, "refresh_expired"},
		"client inactivity":                     {expiredCard(remotesessions.ExpiryInactivityLimit), mcpconnectionattempts.CodeNeedsSignIn, "inactivity_limit"},
		"client maximum duration":               {expiredCard(remotesessions.ExpiryMaximumDuration), mcpconnectionattempts.CodeNeedsSignIn, "maximum_duration"},
		"no refresh token":                      {expiredCard(remotesessions.ExpiryNoRefreshToken), mcpconnectionattempts.CodeNeedsSignIn, "no_refresh_token"},
		"unreadable":                            {expiredCard(remotesessions.ExpirySignInUnreadable), mcpconnectionattempts.CodeStoredSignInUnreadable, "sign_in_unreadable"},
		"registration rejected":                 {expiredCard(remotesessions.ExpiryRegistrationRejected), mcpconnectionattempts.CodeProviderOAuthInvalidClient, "registration_rejected"},
		"different address":                     {remoteSessionCard{ClientID: uuid.NewString(), Unroutable: true}, mcpconnectionattempts.CodeNeedsSignIn, "different_address"},
		"validation rejected":                   {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Rejected: true}, mcpconnectionattempts.CodeRejectedByMember, "validation_rejected"},
		"validation inactive":                   {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Inactive: true}, mcpconnectionattempts.CodeProviderRejected, "validation_inactive"},
		"missing openid":                        {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, IdentityReconnect: true}, mcpconnectionattempts.CodeNeedsSignIn, "identity_scope_missing"},
		"provider outage":                       {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Unavailable: true}, mcpconnectionattempts.CodeRemoteSessionUnavailable, "provider_outage"},
		"tunnel outage":                         {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Unavailable: true, UnavailableTunnel: true}, mcpconnectionattempts.CodeTunnelUnavailable, "tunnel_outage"},
		"outage record unreadable":              {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Unavailable: true, outageUnknown: true}, mcpconnectionattempts.CodeInternalError, "outage_unknown"},
		"sign-in address":                       {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, SignInAddress: true, signInAddressFailure: guardian.AddressNotFound}, mcpconnectionattempts.CodeAddressNotFound, "sign_in_address"},
		"never connected":                       {remoteSessionCard{ClientID: uuid.NewString()}, mcpconnectionattempts.CodeNeedsSignIn, "not_connected"},
		"connected":                             {remoteSessionCard{ClientID: uuid.NewString(), Connected: true}, mcpconnectionattempts.ResultAllowed, "connected"},
		"company sign-in refused":               {remoteSessionCard{ClientID: uuid.NewString(), Chained: true, ChainCheck: chainCheckRejected}, mcpconnectionattempts.CodeNeedsSignIn, "chain_rejected"},
		"company sign-in connected":             {remoteSessionCard{ClientID: uuid.NewString(), Chained: true, ChainCheck: chainCheckConnected}, mcpconnectionattempts.ResultAllowed, "chained"},
		"company sign-in over an expired grant": {remoteSessionCard{ClientID: uuid.NewString(), Expired: true, expiredBecause: remotesessions.ExpiryNoRefreshToken, Chained: true, ChainCheck: chainCheckConnected}, mcpconnectionattempts.ResultAllowed, "chained"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			what, detail := cardHappened(tc.card)
			require.Equal(t, tc.want, what)
			require.Equal(t, tc.detail, detail)
		})
	}

	reregisters := expiredCard(remotesessions.ExpiryRegistrationRejected)
	reregisters.canReregister = true
	what, _ := cardHappened(reregisters)
	require.Equal(t, mcpconnectionattempts.CodeRefreshInvalidClient, what, "connecting again registers a new client")
}

// A direct server page writes a row per card, naming the service connection and its provider.
func TestRecordConsentPage_DirectCardsRecordWhy(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	expired := expiredCard(remotesessions.ExpiryRefreshExpired)
	connected := remoteSessionCard{ClientID: uuid.NewString(), Connected: true}

	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), nil, []remoteSessionCard{expired, connected, {}}, nil)

	row := rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeNeedsSignIn)
	require.Equal(t, "refresh_expired", row.SubReason)
	require.Equal(t, expired.ClientID, row.RemoteSessionClientID)
	require.Equal(t, expired.remoteSessionID.String(), row.RemoteSessionID)
	require.Equal(t, "auth.example.com", row.ProviderHost)
	require.Equal(t, string(mcpconnectionattempts.WhoPerson), row.WhoFixes)
	require.Empty(t, row.MemberID)
	require.Equal(t, connected.ClientID, rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.ResultAllowed).RemoteSessionClientID)
	require.Len(t, rec.Rows(), 2, "a card with no service connection writes nothing")
	rec.RequireNotEnded()
}

// A card the provider stopped accepting the registration for is the admin's to fix when connecting again re-sends it.
func TestRecordConsentPage_RejectedRegistrationIsTheAdmins(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), nil, []remoteSessionCard{expiredCard(remotesessions.ExpiryRegistrationRejected)}, nil)

	row := rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeProviderOAuthInvalidClient)
	require.Equal(t, string(mcpconnectionattempts.WhoAdmin), row.WhoFixes)
	require.Equal(t, "registration_rejected", row.SubReason)
}

// A gateway row needing reconnecting names why its card does.
func TestRecordConsentPage_GatewayRowCarriesItsCardsReason(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	member := uuid.New()
	card := expiredCard(remotesessions.ExpiryNoRefreshToken)
	view := &gatewayConsentView{
		cards:   []remoteSessionCard{card},
		Servers: []gatewayServer{{ServerID: member.String(), Status: gatewayServerReconnect, cardIDs: []string{card.ClientID}}},
	}

	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), gatewayEndpoint(), openState(), view, nil, nil)

	row := rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeNeedsSignIn)
	require.Equal(t, member.String(), row.MemberID)
	require.Equal(t, "no_refresh_token", row.SubReason)
	require.Equal(t, "auth.example.com", row.ProviderHost, "the reason and the host come from the same card")
}

// A listing refused for a credential keeps its own code and the upstream that refused, and the card says why.
func TestRecordConsentPage_GatewayCredentialFailureKeepsItsCode(t *testing.T) {
	t.Parallel()

	gate := &metaGateContext{}
	refused := memberConnectionError{memberUpstreamFailedError{error: memberCredentialError{&metaMemberError{message: "rejected"}}, host: "mcp.example.com"}, mcpconnectionattempts.CodeProviderRejected}
	code, host := gate.credentialListingCause(metaMember{}, refused)
	require.Equal(t, mcpconnectionattempts.CodeProviderRejected, code)
	require.Equal(t, "mcp.example.com", host)

	notConnected := memberNotConnectedError{memberCredentialError{&metaMemberError{message: "not connected"}}}
	code, host = gate.credentialListingCause(metaMember{}, notConnected)
	require.Equal(t, mcpconnectionattempts.Code{}, code, "a member never connected keeps the card's code")
	require.Empty(t, host)

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	member := uuid.New()
	card := remoteSessionCard{ClientID: uuid.NewString(), Connected: true}
	view := &gatewayConsentView{
		cards: []remoteSessionCard{card},
		Servers: []gatewayServer{{
			ServerID: member.String(), Status: gatewayServerReconnect, cardIDs: []string{card.ClientID},
			cause: mcpconnectionattempts.CodeProviderRejected, upstreamHost: "mcp.example.com",
		}},
	}
	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), gatewayEndpoint(), openState(), view, nil, nil)

	row := rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeProviderRejected)
	require.Equal(t, "mcp.example.com", row.ProviderHost)
	require.Equal(t, "reconnect", row.SubReason, "the card looked connected, so only the listing says why")
}

// Card rows are best effort: without the record of what was written, a render writes none rather than repeats.
func TestRecordConsentPage_DirectCardsSkipWhenTheirRecordIsUnreadable(t *testing.T) {
	t.Parallel()

	service, rec, mr := memberStatusService(t)
	mr.Close()
	cards := []remoteSessionCard{expiredCard(remotesessions.ExpiryNoRefreshToken)}
	for range 2 {
		service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), nil, cards, nil)
	}
	rec.RequireNothing()
}

// A company sign-in serving a card over an expired personal grant names the client, not that grant.
func TestRecordConsentPage_ChainedCardNamesNoPersonalGrant(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	card := expiredCard(remotesessions.ExpiryNoRefreshToken)
	card.Chained, card.ChainCheck = true, chainCheckConnected
	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), nil, []remoteSessionCard{card}, nil)

	row := rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.ResultAllowed)
	require.Equal(t, card.ClientID, row.RemoteSessionClientID)
	require.Empty(t, row.RemoteSessionID)
}

// When a sign-in address stops a gateway server, its code, detail and host come from the card that has it.
func TestRecordConsentPage_GatewayAddressComesWithItsCard(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	member := uuid.New()
	outage := remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Unavailable: true, issuerURL: "https://outage.example.com"}
	blocked := remoteSessionCard{ClientID: uuid.NewString(), Connected: true, SignInAddress: true, signInAddressFailure: guardian.AddressNotAllowed, issuerURL: "https://blocked.example.com"}
	view := &gatewayConsentView{
		cards:   []remoteSessionCard{outage, blocked},
		Servers: []gatewayServer{{ServerID: member.String(), Status: gatewayServerUnavailable, cardIDs: []string{outage.ClientID, blocked.ClientID}, address: guardian.AddressNotAllowed, signInAddress: true}},
	}
	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), gatewayEndpoint(), openState(), view, nil, nil)

	row := rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeAddressNotAllowed)
	require.Equal(t, "sign_in_address", row.SubReason)
	require.Equal(t, "blocked.example.com", row.ProviderHost)
}
