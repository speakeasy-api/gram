package platformmcp

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
)

var ErrInventoryCursorInvalid = errors.New("invalid platform MCP inventory cursor")

type inventoryCursor struct {
	OrganizationID string `json:"organization_id"`
	Binding        string `json:"binding"`
	ProjectID      string `json:"project_id"`
	Query          string `json:"query"`
	AfterMCPID     string `json:"after_mcp_id"`
}

type inventoryCursorCodec struct {
	key signedCursorKey
}

func newInventoryCursorCodec(keyMaterial string) (*inventoryCursorCodec, error) {
	if keyMaterial == "" {
		return nil, ErrInventoryCursorInvalid
	}
	return &inventoryCursorCodec{key: newSignedCursorKey("platform-mcp-inventory-cursor", keyMaterial)}, nil
}

func (c *inventoryCursorCodec) Encode(cursor inventoryCursor) (string, error) {
	if c == nil || len(c.key) == 0 || cursor.OrganizationID == "" || cursor.Binding == "" || cursor.ProjectID == "" || cursor.AfterMCPID == "" || cursor.Query != "" {
		return "", ErrInventoryCursorInvalid
	}
	token, err := sealCursor(c.key, cursor)
	if err != nil {
		return "", fmt.Errorf("encode Platform MCP inventory cursor: %w", err)
	}
	return token, nil
}

func (c *inventoryCursorCodec) Decode(value string, principal Principal, projectID uuid.UUID, query string) (uuid.UUID, error) {
	binding := principalCursorBinding(principal)
	if c == nil || len(c.key) == 0 || value == "" || principal.OrganizationID == "" || binding == "" || projectID == uuid.Nil || normalizeInventoryQuery(query) != "" {
		return uuid.Nil, ErrInventoryCursorInvalid
	}
	cursor, ok := openCursor[inventoryCursor](c.key, value)
	if !ok || cursor.OrganizationID != principal.OrganizationID || cursor.Binding != binding || cursor.ProjectID != projectID.String() || cursor.Query != "" {
		return uuid.Nil, ErrInventoryCursorInvalid
	}
	after, err := uuid.Parse(cursor.AfterMCPID)
	if err != nil {
		return uuid.Nil, ErrInventoryCursorInvalid
	}
	return after, nil
}

func inventoryMCPServerIDs(rows []platformrepo.ListPlatformMCPInventoryRow) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		if row.McpServerID != uuid.Nil {
			ids = append(ids, row.McpServerID)
		}
	}
	return ids
}

// inventoryDistributions keys plugin membership by MCP server, which is what
// plugin_servers records. Keying it by registration would report no plugin for
// every dashboard-managed and legacy MCP, because only a registration-backed
// one has a registration to key on.
func inventoryDistributions(rows []platformrepo.ListPlatformMCPInventoryPluginMembershipsRow) map[uuid.UUID][]MCPDistribution {
	byMCPServer := make(map[uuid.UUID][]MCPDistribution)
	for _, row := range rows {
		if !row.McpServerID.Valid {
			continue
		}
		byMCPServer[row.McpServerID.UUID] = append(byMCPServer[row.McpServerID.UUID], MCPDistribution{
			PluginID:         row.PluginID.String(),
			PluginName:       row.PluginName,
			PluginSlug:       row.PluginSlug,
			State:            row.State.String,
			PublicationState: row.PublicationState.String,
		})
	}
	return byMCPServer
}

func mcpFromInventoryRow(row platformrepo.ListPlatformMCPInventoryRow, distributions map[uuid.UUID][]MCPDistribution) MCP {
	return mcpFromInventory(
		row.McpServerID, row.ProjectID, row.ProjectName, row.ProjectSlug, row.McpName.String, row.McpSlug.String, row.Visibility,
		inventoryModel(row.RemoteMcpServerID, row.TunneledMcpServerID, row.UnproxiedMcpServerID), inventoryBackendKind(row.RemoteMcpServerID, row.TunneledMcpServerID, row.ToolsetID, row.UnproxiedMcpServerID), row.UpstreamUrl, row.RegistrationID, row.SourceKind, row.RegistrationStatus,
		row.RegistrationRemoteMcpServerID, row.RegistrationUserSessionIssuerID, row.RegistrationMcpServerID, row.RegistrationMcpEndpointID,
		row.ReadinessState, timestampString(row.ReadinessCheckedAt.Time, row.ReadinessCheckedAt.Valid), timestampString(row.ReadinessExpiresAt.Time, row.ReadinessExpiresAt.Valid), distributions,
	)
}

func mcpFromInventoryItem(row platformrepo.GetPlatformMCPInventoryItemRow, distributions map[uuid.UUID][]MCPDistribution) MCP {
	return mcpFromInventory(
		row.McpServerID, row.ProjectID, row.ProjectName, row.ProjectSlug, row.McpName.String, row.McpSlug.String, row.Visibility,
		inventoryModel(row.RemoteMcpServerID, row.TunneledMcpServerID, row.UnproxiedMcpServerID), inventoryBackendKind(row.RemoteMcpServerID, row.TunneledMcpServerID, row.ToolsetID, row.UnproxiedMcpServerID), row.UpstreamUrl, row.RegistrationID, row.SourceKind, row.RegistrationStatus,
		row.RegistrationRemoteMcpServerID, row.RegistrationUserSessionIssuerID, row.RegistrationMcpServerID, row.RegistrationMcpEndpointID,
		row.ReadinessState, timestampString(row.ReadinessCheckedAt.Time, row.ReadinessCheckedAt.Valid), timestampString(row.ReadinessExpiresAt.Time, row.ReadinessExpiresAt.Valid), distributions,
	)
}

func mcpFromInventory(id, projectID uuid.UUID, projectName, projectSlug, name, slug, visibility, model string, backendKind MCPBackendKind, upstreamURL string, registrationID uuid.UUID, sourceKind, registrationStatus string, registrationRemoteID, registrationIssuerID, registrationMCPID, registrationEndpointID uuid.NullUUID, readinessState, checkedAt, expiresAt string, distributions map[uuid.UUID][]MCPDistribution) MCP {
	enabledState := "unknown"
	switch visibility {
	case "private", "public":
		enabledState = "enabled"
	case "disabled":
		enabledState = "disabled"
	}

	mcp := MCP{
		ID:               id.String(),
		ProjectID:        projectID.String(),
		ProjectName:      projectName,
		ProjectSlug:      projectSlug,
		Name:             name,
		Slug:             slug,
		Version:          "",
		Visibility:       visibility,
		EffectiveEnabled: enabledState == "enabled",
		EnabledState:     enabledState,
		Model:            "",
		BackendKind:      backendKind,
		UpstreamURL:      "",
		Source:           MCPSource{Kind: ""},
		Registration:     nil,
		Readiness:        MCPReadiness{State: "", CheckedAt: "", ExpiresAt: ""},
		Distributions:    []MCPDistribution{},
		Operations:       []string{"read"},
		DashboardPath:    "",
		// The inventory projection never reads a server's tool list: only the
		// server detail does, and it fills this in after the read.
		ToolExposure: nil,
		sourceURL:    upstreamURLSearchKey(upstreamURL),
	}

	// Every model can be carried by a plugin, so membership is attached before
	// the model switch rather than inside the registration-backed branch.
	if memberships := distributions[id]; memberships != nil {
		mcp.Distributions = memberships
	}

	switch {
	case registrationID != uuid.Nil:
		mcp.Model = "platform_managed"
		if backendKind == MCPBackendRemote {
			mcp.UpstreamURL = agentSafeUpstreamURL(upstreamURL)
		}
		mcp.Source = MCPSource{Kind: inventorySourceKind(sourceKind)}
		mcp.Registration = &MCPRegistration{
			ID:                 registrationID.String(),
			Status:             registrationStatus,
			ComponentsComplete: registrationRemoteID.UUID != uuid.Nil && registrationIssuerID.UUID != uuid.Nil && registrationMCPID.UUID != uuid.Nil && registrationEndpointID.UUID != uuid.Nil,
		}
		mcp.Readiness = MCPReadiness{State: "unknown", CheckedAt: "", ExpiresAt: ""}
		if readinessState != "" {
			mcp.Readiness = MCPReadiness{State: readinessState, CheckedAt: checkedAt, ExpiresAt: expiresAt}
		}
		// Only confirmed enabled MCPs can expose historical readiness evidence
		// as effective current readiness.
		if enabledState != "enabled" {
			mcp.Readiness = MCPReadiness{State: "unknown", CheckedAt: "", ExpiresAt: ""}
		}
		mcp.Operations = []string{"read", "dashboard_setup"}
		// The registration record is not serialized, so operations carry its
		// completion: lifecycle writes refuse a pending or incomplete
		// registration, and listing them would tell an agent the server is set up.
		if mcp.Registration.Status == registrationStatusRegistered && mcp.Registration.ComponentsComplete {
			mcp.Operations = append(mcp.Operations, "update_mcp_metadata")
			switch visibility {
			case "disabled":
				mcp.Operations = append(mcp.Operations, "enable_mcp")
			case "private":
				mcp.Operations = append(mcp.Operations, "disable_mcp")
			}
		}
		mcp.DashboardPath = "dashboard_mcp_settings"
	case model == "dashboard_managed":
		mcp.Model = model
		if backendKind == MCPBackendRemote {
			mcp.UpstreamURL = agentSafeUpstreamURL(upstreamURL)
		}
		mcp.Source = MCPSource{Kind: "dashboard_source"}
		mcp.Readiness = MCPReadiness{State: "unsupported", CheckedAt: "", ExpiresAt: ""}
		mcp.Operations = []string{"read", "dashboard_setup"}
		mcp.DashboardPath = "dashboard_mcp_settings"
	default:
		mcp.Model = "legacy"
		mcp.Source = MCPSource{Kind: "legacy"}
		// Never infer or probe legacy readiness. The stored Platform readiness
		// table applies only to Platform registrations.
		mcp.Readiness = MCPReadiness{State: "unsupported", CheckedAt: "", ExpiresAt: ""}
		mcp.DashboardPath = "dashboard_mcp_settings"
	}
	return mcp
}

func inventoryModel(remote, tunneled, unproxied uuid.NullUUID) string {
	if validInventoryBackend(remote) || validInventoryBackend(tunneled) || validInventoryBackend(unproxied) {
		return "dashboard_managed"
	}
	// Toolset-backed hosted servers retain the existing legacy ownership model.
	// BackendKind describes what serves the MCP; Model describes which lifecycle
	// owns it, so a hosted/legacy pairing is intentional and compatible.
	return "legacy"
}

func validInventoryBackend(backend uuid.NullUUID) bool {
	return backend.Valid && backend.UUID != uuid.Nil
}

func inventoryBackendKind(remote, tunneled, toolset, unproxied uuid.NullUUID) MCPBackendKind {
	switch {
	case validInventoryBackend(remote):
		return MCPBackendRemote
	case validInventoryBackend(tunneled):
		return MCPBackendTunneled
	case validInventoryBackend(toolset):
		return MCPBackendHosted
	case validInventoryBackend(unproxied):
		return MCPBackendUnproxied
	default:
		return MCPBackendLegacy
	}
}

func inventorySourceKind(sourceKind string) string {
	switch sourceKind {
	case "catalog":
		return "reviewed_catalogue"
	case "remote_url":
		return "user_supplied_url"
	default:
		return sourceKind
	}
}

func timestampString(value time.Time, valid bool) string {
	if !valid {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

// agentSafeUpstreamURL returns the stored remote URL for an inventory reader,
// or "" when it may carry a credential: userinfo or a query key that direct
// registration refuses. Remote updates store URLs without that check, so the
// projection applies it again rather than trusting how the URL was written.
func agentSafeUpstreamURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return ""
	}
	if parsed.RawQuery != "" && !safeDirectRemoteQuery(parsed) {
		return ""
	}
	return raw
}

// upstreamURLSearchKey is the part of a remote URL that inventory search
// matches, mirroring the inventory queries: the URL before its query and
// fragment, and nothing for a URL with userinfo.
func upstreamURLSearchKey(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return ""
	}
	key, _, _ := strings.Cut(raw, "#")
	key, _, _ = strings.Cut(key, "?")
	return key
}
