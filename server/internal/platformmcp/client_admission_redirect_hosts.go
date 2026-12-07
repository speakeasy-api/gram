package platformmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

type RegisteredRedirectClient struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	Source                 string   `json:"source" jsonschema:"registered, cimd for a client ID metadata document, or built_in for the dashboard Inspect client before its first sign-in"`
	Hosts                  []string `json:"hosts"`
	HasUnsupportedRedirect bool     `json:"has_unsupported_redirect"`

	// usableHosts are the hosts with at least one callback that hosted OAuth
	// accepts, which excludes request-capture callbacks it always refuses.
	usableHosts []string
}

// dashboardInspectClientSource marks the built-in Inspect client, which
// sign-in recognizes before it has a registration at the issuer.
const dashboardInspectClientSource = "built_in"

type AffectedRedirectClient struct {
	ID                        string   `json:"id"`
	Name                      string   `json:"name"`
	BlockedHosts              []string `json:"blocked_hosts"`
	FullyBlocked              bool     `json:"fully_blocked" jsonschema:"no registered callback remains usable under the proposed host policy"`
	BlocksUnsupportedRedirect bool     `json:"blocks_unsupported_redirect"`
}

type RedirectHostPreview struct {
	ProposedHosts   []string                 `json:"proposed_hosts"`
	AffectedClients []AffectedRedirectClient `json:"affected_clients" jsonschema:"registrations whose stored callbacks would be blocked under the proposed policy"`
	ReviewToken     string                   `json:"review_token"`
	Note            string                   `json:"note" jsonschema:"what this preview does not check, or for an empty list what removing the restriction means; show it to the user with the affected clients"`
}

// redirectHostPreviewNote states the preview's limit. A metadata document
// client's stored callbacks are the last ones fetched; its next sign-in uses
// the published document, which this preview does not fetch.
// redirectHostClearPreviewNote replaces it for an empty list, which blocks
// no callback by host.
const redirectHostClearPreviewNote = "An empty list removes the host restriction, so no callback is blocked by its host. The other OAuth redirect URI checks still apply."

const redirectHostPreviewNote = "This preview checks stored callbacks and Dashboard Inspect's configured callbacks. A client that uses a client ID metadata document signs in with a callback from its published document, which can differ from the stored one, so it can still be blocked when affected_clients is empty."

func dedicatedRedirectHostIssuer(ctx context.Context, q *usersessionsrepo.Queries, issuer usersessionsrepo.UserSessionIssuer, registration platformrepo.PlatformMcpCatalogRegistration, organizationID string, projectID uuid.UUID) (bool, error) {
	if !issuer.ProjectID.Valid || issuer.ProjectID.UUID != projectID || issuer.AuthorizationServerMode != "endpoint" {
		return false, nil
	}
	attachments, err := q.ListOrganizationManagedUserSessionIssuerMCPServers(ctx, usersessionsrepo.ListOrganizationManagedUserSessionIssuerMCPServersParams{
		UserSessionIssuerID: issuer.ID,
		OrganizationID:      organizationID,
		Cursor:              uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		LimitValue:          2,
	})
	if err != nil {
		return false, fmt.Errorf("check platform mcp redirect host scope: %w", err)
	}
	return len(attachments) == 1 && attachments[0].Kind == "mcp_server" && attachments[0].ID == registration.McpServerID.UUID && attachments[0].ProjectID == projectID, nil
}

// The caller has already authorized the exact registration and checked that the
// issuer is dedicated to its project. Use the dashboard inventory query and host
// normalization, and refuse any unexpected cross-project row before exposing it.
//
// lock takes a share lock on every listed client, for a confirmed write that
// must check its review against callbacks that cannot change before commit.
// An inventory over redirectInventoryLimit clients or redirectInventoryMaxBytes
// is refused with ErrClientAdmissionInventoryTooLarge rather than truncated:
// a review of part of it would understate a change's impact.
func (s *ClientAdmissionService) registeredRedirectClients(ctx context.Context, db platformrepo.DBTX, issuerID uuid.UUID, organizationID string, projectID uuid.UUID, lock bool) ([]RegisteredRedirectClient, error) {
	q := platformrepo.New(db)
	var rows []platformrepo.ListPlatformMCPIssuerRedirectClientsRow
	var err error
	if lock {
		var locked []platformrepo.LockPlatformMCPIssuerRedirectClientsRow
		locked, err = q.LockPlatformMCPIssuerRedirectClients(ctx, platformrepo.LockPlatformMCPIssuerRedirectClientsParams{
			UserSessionIssuerID: issuerID, OrganizationID: organizationID, LimitValue: redirectInventoryLimit + 1,
		})
		for _, row := range locked {
			rows = append(rows, platformrepo.ListPlatformMCPIssuerRedirectClientsRow(row))
		}
	} else {
		rows, err = q.ListPlatformMCPIssuerRedirectClients(ctx, platformrepo.ListPlatformMCPIssuerRedirectClientsParams{
			UserSessionIssuerID: issuerID, OrganizationID: organizationID, LimitValue: redirectInventoryLimit + 1,
		})
	}
	if err != nil {
		return nil, fmt.Errorf("list platform mcp issuer redirect registrations: %w", err)
	}
	if len(rows) > redirectInventoryLimit {
		return nil, ErrClientAdmissionInventoryTooLarge
	}
	for _, row := range rows {
		if row.ProjectID.Valid && row.ProjectID.UUID != projectID {
			return nil, ErrClientAdmissionSharedIssuer
		}
	}
	// The inventory only lists this project's registrations, while sign-in
	// resolves every live registration at the issuer and applies the same
	// policy. Refuse rather than preview a change whose impact it cannot show.
	served, err := q.CountLiveUserSessionIssuerRedirectClients(ctx, issuerID)
	if err != nil {
		return nil, fmt.Errorf("count platform mcp issuer redirect registrations: %w", err)
	}
	if served > redirectInventoryLimit {
		return nil, ErrClientAdmissionInventoryTooLarge
	}
	if served != int64(len(rows)) {
		return nil, ErrClientAdmissionSharedIssuer
	}
	clients := make([]RegisteredRedirectClient, 0, len(rows)+1)
	inspectRegistered := false
	for _, row := range rows {
		source := "registered"
		if row.IsCimd {
			source = "cimd"
		}
		redirectURIs := row.RedirectUris
		if s.dashboardInspectClientID != "" && row.ClientID == s.dashboardInspectClientID {
			redirectURIs = s.dashboardInspectRedirectURIs
			inspectRegistered = true
		}
		clients = append(clients, redirectClient(row.ID.String(), row.ClientName, source, redirectURIs))
	}
	// Sign-in admits the Inspect client on its first use at any issuer and
	// then applies the host policy, so a review covers it before it has a row.
	if !inspectRegistered && s.dashboardInspectClientID != "" && len(s.dashboardInspectRedirectURIs) > 0 {
		clients = append(clients, redirectClient(s.dashboardInspectClientID, "Dashboard Inspect", dashboardInspectClientSource, s.dashboardInspectRedirectURIs))
	}
	encoded, err := json.Marshal(clients)
	if err != nil {
		return nil, fmt.Errorf("encode platform mcp issuer redirect registrations: %w", err)
	}
	if len(encoded) > redirectInventoryMaxBytes {
		return nil, ErrClientAdmissionInventoryTooLarge
	}
	return clients, nil
}

// redirectInventoryLimit and redirectInventoryMaxBytes bound the callback
// inventory a tool result carries. A dedicated issuer's clients are the apps
// its users signed in with, usually a few dozen; past the bound, the dashboard
// shows the inventory and reviews the change instead.
const (
	redirectInventoryLimit    = 200
	redirectInventoryMaxBytes = 64 << 10
)

// redirectInventoryOmittedTooLarge explains a read that leaves out the
// inventory. Preview and apply are refused in that case.
const redirectInventoryOmittedTooLarge = "This issuer has too many registered clients to list here. Review and change its OAuth callback hosts in the dashboard's issuer settings."

func redirectClient(id, name, source string, redirectURIs []string) RegisteredRedirectClient {
	hosts := make(map[string]struct{})
	usable := make(map[string]struct{})
	unsupported := false
	for _, uri := range redirectURIs {
		host, ok := oauthwire.RedirectHost(uri)
		if !ok {
			unsupported = true
			continue
		}
		hosts[host] = struct{}{}
		if !oauthwire.IsCaptureRedirectURI(uri) {
			usable[host] = struct{}{}
		}
	}
	return RegisteredRedirectClient{
		ID: id, Name: name, Source: source,
		Hosts:                  append([]string{}, slices.Sorted(maps.Keys(hosts))...),
		HasUnsupportedRedirect: unsupported,
		usableHosts:            slices.Sorted(maps.Keys(usable)),
	}
}

func previewRedirectHosts(issuer usersessionsrepo.UserSessionIssuer, registrationID uuid.UUID, hosts []string, clients []RegisteredRedirectClient) (RedirectHostPreview, error) {
	token, err := redirectHostReviewTokenFor(issuer, registrationID, hosts, clients)
	if err != nil {
		return RedirectHostPreview{}, err
	}
	affected := make([]AffectedRedirectClient, 0)
	if len(hosts) > 0 {
		for _, client := range clients {
			blocked := make([]string, 0)
			for _, host := range client.Hosts {
				if _, allowed := slices.BinarySearch(hosts, host); !allowed {
					blocked = append(blocked, host)
				}
			}
			if len(blocked) > 0 || client.HasUnsupportedRedirect {
				// A request-capture callback on an allowed host is refused at
				// sign-in anyway, so it does not keep the client usable.
				survives := slices.ContainsFunc(client.usableHosts, func(host string) bool {
					_, allowed := slices.BinarySearch(hosts, host)
					return allowed
				})
				affected = append(affected, AffectedRedirectClient{
					ID: client.ID, Name: client.Name, BlockedHosts: blocked,
					FullyBlocked:              !survives,
					BlocksUnsupportedRedirect: client.HasUnsupportedRedirect,
				})
			}
		}
	}
	note := redirectHostPreviewNote
	if len(hosts) == 0 {
		note = redirectHostClearPreviewNote
	}
	return RedirectHostPreview{ProposedHosts: hosts, AffectedClients: affected, ReviewToken: token, Note: note}, nil
}

// The review token is an optimistic concurrency check, not authorization or
// proof of consent. Compare it only after authorizing the caller and taking
// the same issuer row lock as a management API update.
func redirectHostReviewTokenFor(issuer usersessionsrepo.UserSessionIssuer, registrationID uuid.UUID, hosts []string, clients []RegisteredRedirectClient) (string, error) {
	usable := make([][]string, 0, len(clients))
	for _, client := range clients {
		usable = append(usable, client.usableHosts)
	}
	state, err := json.Marshal([]any{issuer.ID, issuer.UpdatedAt.Time, registrationID, hosts, clients, usable})
	if err != nil {
		return "", fmt.Errorf("encode platform mcp redirect host review: %w", err)
	}
	digest := sha256.Sum256(state)
	return hex.EncodeToString(digest[:]), nil
}
