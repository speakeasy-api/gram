package usersessions

import (
	"context"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// SetDashboardInspectClientRedirects configures the built-in Inspect
// registration's effective callbacks at server startup.
func (s *Service) SetDashboardInspectClientRedirects(clientID string, redirectURIs []string) {
	s.dashboardInspectClientID = clientID
	s.dashboardInspectRedirectURIs = slices.Clone(redirectURIs)
}

func (s *Service) registeredRedirectClients(ctx context.Context, q *repo.Queries, issuer repo.UserSessionIssuer, orgID string) ([]*types.UserSessionIssuerRegisteredRedirectClient, error) {
	rows, err := q.ListOrganizationUserSessionIssuerRedirectClients(ctx, repo.ListOrganizationUserSessionIssuerRedirectClientsParams{
		UserSessionIssuerID: issuer.ID,
		OrganizationID:      orgID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list issuer redirect registrations").LogError(ctx, s.logger)
	}

	// The caller has organization read access. Project-owned registrations
	// additionally require the same project read as the client-management view.
	// Do not expose a partial inventory for evaluating impact across the issuer.
	projects := make(map[uuid.UUID]struct{})
	if issuer.ProjectID.Valid {
		projects[issuer.ProjectID.UUID] = struct{}{}
	}
	for _, row := range rows {
		if row.ProjectID.Valid {
			projects[row.ProjectID.UUID] = struct{}{}
		}
	}
	if len(projects) > 0 {
		checks := make([]authz.Check, 0, len(projects))
		for projectID := range projects {
			checks = append(checks, authz.Project(authz.ProjectIDOf(projectID)).Read())
		}
		decisions, err := s.authz.Decide(ctx, checks...)
		if err != nil {
			return nil, err
		}
		if !decisions.AllAllowed {
			return nil, nil
		}
	}

	clients := make([]*types.UserSessionIssuerRegisteredRedirectClient, 0, len(rows))
	for _, row := range rows {
		source := types.UserSessionIssuerRegisteredRedirectClientSource("registered")
		if row.IsCimd {
			source = "cimd"
		}
		hosts := make(map[string]struct{})
		unsupported := false
		redirectURIs := row.RedirectUris
		if s.dashboardInspectClientID != "" && row.ClientID == s.dashboardInspectClientID {
			redirectURIs = s.dashboardInspectRedirectURIs
		}
		for _, redirectURI := range redirectURIs {
			host, ok := oauthwire.RedirectHost(redirectURI)
			if !ok {
				unsupported = true
				continue
			}
			hosts[host] = struct{}{}
		}
		clients = append(clients, &types.UserSessionIssuerRegisteredRedirectClient{
			ID:                     row.ID.String(),
			Name:                   row.ClientName,
			Source:                 source,
			Hosts:                  append([]string{}, slices.Sorted(maps.Keys(hosts))...),
			HasUnsupportedRedirect: unsupported,
		})
	}
	return clients, nil
}
