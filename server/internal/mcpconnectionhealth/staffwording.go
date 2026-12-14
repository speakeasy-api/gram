package mcpconnectionhealth

import (
	"context"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
)

// StaffProblem is a problem to word for staff, with the one MCP server it is on, if any.
type StaffProblem struct {
	Problem  problems.Problem
	ServerID string
}

// StaffWording is a problem in the dashboard's words, with people hidden.
type StaffWording struct {
	Headline string
	// ServerName names the problem's live MCP server, empty when it has none.
	ServerName string
}

// WordForStaff words the project's problems as the dashboard does while people are hidden: no person is read or named.
// When names cannot be read it still words every problem, generically and with no server name, and returns the error.
func WordForStaff(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID, ps []StaffProblem) ([]StaffWording, error) {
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
	out := make([]StaffWording, len(ps))
	for i, p := range ps {
		out[i].Headline = headline(n, p.Problem, scopeName(n, p.Problem))
		if row, ok := n.lookup(p.ServerID, "mcp"); ok && row.Kind == "mcp" {
			out[i].ServerName = row.Name
		}
	}
	return out, err
}
