package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/authz"

	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
)

// errConsentPreviewNothingConnected refuses a preview while no card is connected.
var errConsentPreviewNothingConnected = errors.New("no service is connected for the tool preview")

// consentDirectPreviewAuth uses the same offered choices and authorization as
// approval. A successful preview always captures a typed choice or no auth.
func (s *Service) consentDirectPreviewAuth(ctx context.Context, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, posted string) (*authClientResolution, error) {
	var selected uuid.UUID
	if posted != "" {
		id, err := uuid.Parse(posted)
		if err != nil || id == uuid.Nil {
			return nil, errConsentConfigurationChanged
		}
		// Resolve the posted offer exactly. A card may have become stale;
		// let token resolution report why this credential cannot preview.
		selected = id
	} else {
		cards, err := s.buildRemoteSessionCards(ctx, endpoint, state, false, nil)
		if err != nil {
			return nil, fmt.Errorf("build consent connection cards: %w", err)
		}
		auth, err := s.directConsentAuthChoice(ctx, endpoint, state, cards, uuid.Nil)
		if err != nil {
			return nil, err
		}
		// Offers exist, but none this person may use: that is no access, not a changed configuration.
		if auth != nil && auth.Status == consentAuthNoAccess {
			return nil, errAuthClientNoAccess
		}
		if option := auth.Selected(); option != nil {
			if option.Type == authz.AuthClientTypeEMA {
				return nil, errConsentNoUsableConnection
			}
			selected = option.ID
		} else {
			if _, err := s.consentDirectAuthClientPick(ctx, endpoint, state, "", nil, cards); err != nil {
				// A choice left open among usable credentials is not "nothing connected";
				// an offer that needs reconnecting is.
				nothingUsable := auth != nil && !slices.ContainsFunc(auth.Options, consentAuthClientOption.Usable)
				if auth == nil {
					nothingUsable = len(cards) > 0 && !slices.ContainsFunc(cards, func(card remoteSessionCard) bool {
						return card.Connected && !card.connectionDown()
					})
				}
				if errors.Is(err, errConsentNoUsableConnection) && nothingUsable {
					return nil, fmt.Errorf("%w: %w", errConsentPreviewNothingConnected, err)
				}
				return nil, err
			}
			res := gapResolution("")
			res.outcome = authClientNoAuth
			return &res, nil
		}
	}
	ctx, err := s.contextForSessionSubject(ctx, endpoint, *state.Subject, "consent:"+state.ID, state.ClientID)
	if err != nil {
		return nil, fmt.Errorf("stamp consent subject context: %w", err)
	}
	res, err := s.resolveAuthClientChoiceForConsent(withTypedConsentAuth(withMandatoryAdmission(ctx)), endpoint.OrganizationID, endpoint.McpServerID.UUID, endpoint.ProjectID, selected, *state.Subject)
	if err != nil {
		return nil, err
	}
	if res.outcome == authClientNoAccess {
		return nil, errAuthClientNoAccess
	}
	if res.outcome != authClientResolved && res.outcome != authClientLegacy {
		return nil, errConsentConfigurationChanged
	}
	return &res, nil
}

// bindDirectConsentInventory prevents one transport attempt from mixing tools
// or upstream sessions from different credentials. Nil means legacy capture;
// a pointer to the nil UUID means an enforced, explicitly no-auth capture.
func bindDirectConsentInventory(draft *consentToolInventory, auth *authClientResolution) error {
	var selected *uuid.UUID
	if auth != nil {
		id := auth.clientID
		selected = &id
	}
	if draft.DirectAuthClient != nil || draft.McpSessionID != "" || draft.Complete || len(draft.Tools) > 0 {
		if !sameConsentAuthClient(draft.DirectAuthClient, selected) {
			return errConsentConfigurationChanged
		}
	}
	draft.DirectAuthClient = selected
	return nil
}

func sameConsentAuthClient(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// validateDirectConsentInventory leaves hosted and builtin inventories alone;
// only proxied direct servers capture a typed outbound credential.
func (s *Service) validateDirectConsentInventory(ctx context.Context, endpoint *ResolvedMcpEndpoint, inventory *consentToolInventory, picks map[uuid.UUID]uuid.UUID) error {
	if inventory == nil || !endpoint.McpServerID.Valid || endpoint.ToolsetID.Valid || endpoint.MetaMcpServerID.Valid {
		return nil
	}
	server, err := mcpserversrepo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: endpoint.McpServerID.UUID, ProjectID: endpoint.ProjectID})
	if err != nil {
		return fmt.Errorf("load consent backend: %w", err)
	}
	if !server.RemoteMcpServerID.Valid && !server.TunneledMcpServerID.Valid {
		return nil
	}
	selected := picks[endpoint.McpServerID.UUID]
	if !sameConsentAuthClient(inventory.DirectAuthClient, &selected) {
		return errConsentConfigurationChanged
	}
	return nil
}
