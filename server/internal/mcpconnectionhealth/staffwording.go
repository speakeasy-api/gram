package mcpconnectionhealth

import (
	"cmp"
	"context"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
)

// StaffProblem is a problem to word for staff, with the one MCP server it is on, if any.
type StaffProblem struct {
	Problem  problems.Problem
	ServerID string
}

// StaffWording is a problem in the dashboard's words, with people hidden.
type StaffWording struct {
	Headline string
	// AlertHeadline, AlertCause and AlertFix are a staff alert's lines, with names literal. Only worded by slug.
	AlertHeadline, AlertCause, AlertFix string
	// AlertServers names the problem's servers when AlertHeadline does not, as "on `a`". Only worded by slug.
	AlertServers string
	// ServerName names the problem's live MCP server, empty when it has none.
	ServerName string
	// ServerSlug is the slug of the problem's live MCP server, empty when it has none or no slug.
	ServerSlug string
}

// WordForStaff words the project's problems as the dashboard does while people are hidden: no person is read or named.
// bySlug names servers in the headline by slug, else id, never by their free-text names. When names cannot be read
// it still words every problem, generically and with no server name, and returns the error.
func WordForStaff(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID, ps []StaffProblem, bySlug bool) ([]StaffWording, error) {
	c := caller{organizationID: organizationID, projectID: projectID, ownSubjects: nil, peopleHidden: true, demo: false, problemKey: nil}
	ids := newCollector()
	for _, p := range ps {
		listedIDs(ids, p.Problem)
		ids.server(p.ServerID)
	}
	n, err := resolve(ctx, db, c, ids)
	if err != nil {
		n = names{servers: map[string][]repo.ListServerNamesRow{}, people: map[string]person{}, providers: map[string]string{}, hidden: &anonymous{labels: map[string]int{}, problemKey: nil, unnumbered: false}}
	}
	worded, literally := n, n
	if bySlug {
		worded.servers = namedBySlug(n.servers, organizationID, projectID)
		literally.servers = namedLiterally(worded.servers, organizationID, projectID)
	}
	out := make([]StaffWording, len(ps))
	for i, p := range ps {
		out[i].Headline = headline(worded, p.Problem, scopeName(worded, p.Problem))
		if bySlug {
			out[i].AlertHeadline, out[i].AlertCause, out[i].AlertFix = alertHeadline(literally, p.Problem), alertCause(p.Problem), alertFix(p.Problem)
			out[i].AlertServers = alertServers(literally, p.Problem, out[i].AlertHeadline, p.ServerID)
		}
		if row, ok := n.lookup(p.ServerID, "mcp"); ok && row.Kind == "mcp" {
			out[i].ServerName, out[i].ServerSlug = row.Name, row.Slug
		}
	}
	return out, err
}

// namedLiterally marks every server name as literal, except the Organization and Project Gateways'.
func namedLiterally(servers map[string][]repo.ListServerNamesRow, organizationID string, projectID uuid.UUID) map[string][]repo.ListServerNamesRow {
	ours := map[uuid.UUID]bool{orggateway.GatewayID(organizationID): true, orggateway.ProjectGatewayID(organizationID, projectID): true}
	out := make(map[string][]repo.ListServerNamesRow, len(servers))
	for id, rows := range servers {
		for _, row := range rows {
			if !ours[row.ID] {
				row.Name = literal(row.Name)
			}
			out[id] = append(out[id], row)
		}
	}
	return out
}

// namedBySlug names every server row by its slug, else its id. The Organization and Project
// Gateways keep their names: Speakeasy writes them.
func namedBySlug(servers map[string][]repo.ListServerNamesRow, organizationID string, projectID uuid.UUID) map[string][]repo.ListServerNamesRow {
	ours := map[uuid.UUID]bool{orggateway.GatewayID(organizationID): true, orggateway.ProjectGatewayID(organizationID, projectID): true}
	out := make(map[string][]repo.ListServerNamesRow, len(servers))
	for id, rows := range servers {
		for _, row := range rows {
			if !ours[row.ID] {
				row.Name = cmp.Or(row.Slug, row.ID.String())
			}
			out[id] = append(out[id], row)
		}
	}
	return out
}
