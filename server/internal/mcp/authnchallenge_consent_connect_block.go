package mcp

import (
	"slices"

	"github.com/google/uuid"
)

const (
	connectBlockNoAccess = "You don't have access to this server."
	connectBlockAdmin    = "Ask your administrator."
)

// connectBlocked is why connecting a service can't work for this person now.
type connectBlocked struct {
	blocked bool
	// Why is the line shown beside the disabled button; empty when the
	// card's status line already says why and no button is shown.
	Why string
	// Status and Reason replace the status line of a card without a live grant.
	Status string
	Reason string
}

// Blocked reports a connect that can't work.
func (b connectBlocked) Blocked() bool { return b.blocked }

// ShowsButton reports a blocked connect that still shows its button, disabled.
func (b connectBlocked) ShowsButton() bool { return b.blocked && b.Why != "" }

// adminGapReasons are auth client gaps only an administrator can fix.
var adminGapReasons = []string{
	authClientReasonClientDisabled, authClientReasonClientDeleted, authClientReasonClientGone, authClientReasonUnassociated,
	authClientReasonRegistration, authClientReasonDetached, authClientReasonNotPermitted, authClientReasonSetup,
}

// connectBlock decides whether a fresh connect of card can succeed for this
// person, from state the page already loaded. auth is the server's credential
// choice, nil where service cards decide. The connect action checks it again.
func connectBlock(card remoteSessionCard, auth *consentServerAuth, access consentAccessDecision) connectBlocked {
	registration, _ := uuid.Parse(card.ClientID)
	switch {
	case access.deniesPersonalConnect():
		return connectBlocked{blocked: true, Why: connectBlockNoAccess, Status: "", Reason: ""}
	case auth.deniesRegistration(registration):
		// No request link: access to an auth client comes from its audience, which can't be requested.
		return connectBlocked{blocked: true, Why: connectBlockNoAccess, Status: "", Reason: ""}
	case card.SignInAddress:
		return connectBlocked{blocked: true, Why: "", Status: "", Reason: ""}
	case auth.adminOnlyRegistration(registration), card.cannotStartSignIn, card.signsInToTwoResources:
		return connectBlocked{blocked: true, Why: connectBlockAdmin, Status: "Can't connect", Reason: "This service's sign-in isn't set up yet."}
	}
	return connectBlocked{blocked: false, Why: "", Status: "", Reason: ""}
}

// deniesPersonalConnect reports a person whose own mcp:connect was denied,
// whatever an agent they may approve for can do: signing in checks the person.
func (d consentAccessDecision) deniesPersonalConnect() bool {
	switch d.access {
	case consentAccessRefused, consentAccessBlocked, consentAccessAgentOnly, consentAccessAgentsUnknown:
		return true
	case consentAccessOpen, consentAccessUnknown:
	}
	return false
}

// deniesRegistration reports a registration offered only by auth clients this person may not use.
func (a *consentServerAuth) deniesRegistration(registration uuid.UUID) bool {
	return a != nil && a.deniedRegistrations[registration] && !slices.ContainsFunc(a.Options, func(o consentAuthClientOption) bool {
		return o.registrationID.Valid && o.registrationID.UUID == registration
	})
}

// adminOnlyRegistration reports a registration no offer can serve until an
// administrator acts. Gaps the person fixes by choosing don't count.
func (a *consentServerAuth) adminOnlyRegistration(registration uuid.UUID) bool {
	if a == nil {
		return false
	}
	if a.Status == consentAuthSetupIncomplete {
		return true
	}
	offered := false
	for _, o := range a.Options {
		if !o.registrationID.Valid || o.registrationID.UUID != registration {
			continue
		}
		if !slices.Contains(adminGapReasons, o.gapReason) {
			return false
		}
		offered = true
	}
	return offered
}

// setConnectBlocks decides each card's block where the card offers Connect.
func setConnectBlocks(cards []remoteSessionCard, auth *consentServerAuth, access consentAccessDecision) {
	for i := range cards {
		if cards[i].OffersConnect() {
			cards[i].ConnectBlock = connectBlock(cards[i], auth, access)
		}
	}
}
