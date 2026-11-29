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
	Source                 string   `json:"source"`
	Hosts                  []string `json:"hosts"`
	HasUnsupportedRedirect bool     `json:"has_unsupported_redirect"`
}

type AffectedRedirectClient struct {
	ID                        string   `json:"id"`
	Name                      string   `json:"name"`
	BlockedHosts              []string `json:"blocked_hosts"`
	FullyBlocked              bool     `json:"fully_blocked" jsonschema:"no registered callback remains usable under the proposed host policy"`
	BlocksUnsupportedRedirect bool     `json:"blocks_unsupported_redirect"`
}

type RedirectHostPreview struct {
	ProposedHosts   []string                 `json:"proposed_hosts"`
	AffectedClients []AffectedRedirectClient `json:"affected_clients" jsonschema:"registrations with callbacks that would be blocked under the proposed policy"`
	ReviewToken     string                   `json:"review_token"`
}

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
func registeredRedirectClients(ctx context.Context, q *usersessionsrepo.Queries, issuerID uuid.UUID, organizationID string, projectID uuid.UUID) ([]RegisteredRedirectClient, error) {
	rows, err := q.ListOrganizationUserSessionIssuerRedirectClients(ctx, usersessionsrepo.ListOrganizationUserSessionIssuerRedirectClientsParams{
		UserSessionIssuerID: issuerID,
		OrganizationID:      organizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("list platform mcp issuer redirect registrations: %w", err)
	}
	for _, row := range rows {
		if row.ProjectID.Valid && row.ProjectID.UUID != projectID {
			return nil, ErrClientAdmissionSharedIssuer
		}
	}
	clients := make([]RegisteredRedirectClient, 0, len(rows))
	for _, row := range rows {
		source := "registered"
		if row.IsCimd {
			source = "cimd"
		}
		hosts := make(map[string]struct{})
		unsupported := false
		for _, uri := range row.RedirectUris {
			if host, ok := oauthwire.RedirectHost(uri); ok {
				hosts[host] = struct{}{}
			} else {
				unsupported = true
			}
		}
		clients = append(clients, RegisteredRedirectClient{
			ID: row.ID.String(), Name: row.ClientName, Source: source,
			Hosts: append([]string{}, slices.Sorted(maps.Keys(hosts))...), HasUnsupportedRedirect: unsupported,
		})
	}
	return clients, nil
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
				affected = append(affected, AffectedRedirectClient{
					ID: client.ID, Name: client.Name, BlockedHosts: blocked,
					FullyBlocked:              len(blocked) == len(client.Hosts),
					BlocksUnsupportedRedirect: client.HasUnsupportedRedirect,
				})
			}
		}
	}
	return RedirectHostPreview{ProposedHosts: hosts, AffectedClients: affected, ReviewToken: token}, nil
}

// The review token is an optimistic concurrency check, not authorization or
// proof of consent. Compare it only after authorizing the caller and taking
// the same issuer row lock as a management API update.
func redirectHostReviewTokenFor(issuer usersessionsrepo.UserSessionIssuer, registrationID uuid.UUID, hosts []string, clients []RegisteredRedirectClient) (string, error) {
	state, err := json.Marshal([]any{issuer.ID, issuer.UpdatedAt.Time, registrationID, hosts, clients})
	if err != nil {
		return "", fmt.Errorf("encode platform mcp redirect host review: %w", err)
	}
	digest := sha256.Sum256(state)
	return hex.EncodeToString(digest[:]), nil
}
