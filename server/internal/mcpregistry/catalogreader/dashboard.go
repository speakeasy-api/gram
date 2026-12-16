package catalogreader

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
)

// DashboardServerDetails is the dashboard's full view of one published
// catalogue server, every remote included.
type DashboardServerDetails struct {
	Title       *string
	IconURL     *string
	Meta        map[string]any
	Name        string
	Description string
	Version     string
	Remotes     []*types.ExternalMCPRemote
}

// DashboardDetails reads one published server through the discovery lookup,
// which enforces publication, lifecycle and validity.
func (r *NativeReader) DashboardDetails(ctx context.Context, name string) (*DashboardServerDetails, error) {
	entry, err := r.discoveryEntry(ctx, name)
	if err != nil {
		return nil, err
	}
	return decodeDashboardDetails(entry.Data)
}

// discoveryEntry deliberately does not use the retained GetByName lookup.
func (r *NativeReader) discoveryEntry(ctx context.Context, name string) (mcpregistry.Entry, error) {
	source, ok := r.source.(interface {
		LookupDiscoveryVersion(context.Context, string, string, bool) (mcpregistry.Entry, error)
	})
	if !ok {
		return mcpregistry.Entry{}, fmt.Errorf("native discovery lookup unavailable")
	}
	entry, err := source.LookupDiscoveryVersion(ctx, name, "latest", false)
	if err != nil {
		return mcpregistry.Entry{}, fmt.Errorf("lookup catalog discovery version: %w", err)
	}
	return entry, nil
}

func decodeDashboardDetails(body []byte) (*DashboardServerDetails, error) {
	var enrichment struct {
		Server struct {
			Title *string `json:"title"`
			Icons []struct {
				Src string `json:"src"`
			} `json:"icons"`
		} `json:"server"`
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(body, &enrichment); err != nil {
		return nil, fmt.Errorf("decode detail enrichment: %w", err)
	}
	var icon *string
	if len(enrichment.Server.Icons) > 0 {
		icon = &enrichment.Server.Icons[0].Src
	}

	var serverResp serverDetailsEntry
	if err := json.Unmarshal(body, &serverResp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	var remotes []*types.ExternalMCPRemote
	for _, r := range serverResp.Server.Remotes {
		remotes = append(remotes, &types.ExternalMCPRemote{
			URL: r.URL, TransportType: r.Type,
			Headers:   toExternalMCPRemoteHeaders(r.Headers),
			Variables: toExternalMCPRemoteVariables(r.Variables),
		})
	}
	// Tool declarations carried in _meta pass through as opaque metadata and are
	// not interpreted. Live discovery is separate.
	return &DashboardServerDetails{
		Title: enrichment.Server.Title, IconURL: icon, Meta: enrichment.Meta,
		Name:        serverResp.Server.Name,
		Description: serverResp.Server.Description,
		Version:     serverResp.Server.Version,
		Remotes:     remotes,
	}, nil
}
