package publicsecrets

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
)

// PublicServer is a public MCP server that uses stored secrets.
type PublicServer struct {
	ID          uuid.UUID
	Name        string
	Slug        string
	ProjectID   uuid.UUID
	ProjectSlug string
	ProjectName string
	// SecretNames are the names of the stored secrets: environment variables
	// for a server over a toolset, headers for a server over a remote MCP
	// server. Never their values. The API does not return them: the list is
	// read by organization admins, who may not read the project's
	// environments.
	SecretNames []string
}

// ListPublicServers returns the organization's public MCP servers that use
// stored secrets, ordered by project and then by name. It answers the same
// question CheckPublishable asks, for every public server at once, whether or
// not the block is on. Admins read it before turning the block on, to see
// which servers' anonymous calls it will refuse.
//
// Servers over a toolset are judged on the stored secrets their calls load,
// and servers over a remote MCP server on the stored credential headers they
// send upstream. Other servers carry no stored secrets of the owner's.
func ListPublicServers(ctx context.Context, db DBTX, organizationID string) ([]PublicServer, error) {
	servers, err := mcpserversrepo.New(db).ListPublicMCPServersWithProjectsByOrganizationID(ctx, organizationID)
	if err != nil {
		return nil, fmt.Errorf("list organization public MCP servers: %w", err)
	}

	result := []PublicServer{}
	for _, server := range servers {
		var names []string
		switch {
		case server.ToolsetID.Valid:
			names, err = ToolsetSecretNames(ctx, db, server.ProjectID, server.ToolsetID.UUID)
		case server.RemoteMcpServerID.Valid:
			names, err = RemoteSecretNames(ctx, db, server.ProjectID, server.RemoteMcpServerID.UUID)
		default:
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list stored secrets of MCP server %s: %w", server.ID, err)
		}
		if len(names) == 0 {
			continue
		}
		result = append(result, PublicServer{
			ID:          server.ID,
			Name:        cmp.Or(server.Name.String, server.Slug.String, "Unnamed MCP server"),
			Slug:        server.Slug.String,
			ProjectID:   server.ProjectID,
			ProjectSlug: server.ProjectSlug,
			ProjectName: server.ProjectName,
			SecretNames: names,
		})
	}

	slices.SortFunc(result, func(a, b PublicServer) int {
		return cmp.Or(
			cmp.Compare(a.ProjectName, b.ProjectName),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.ID.String(), b.ID.String()),
		)
	})
	return result, nil
}
