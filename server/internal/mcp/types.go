package mcp

import (
	"encoding/json"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
)

// ToolMode specifies whether tools should be loaded statically or dynamically.
type ToolMode string

const (
	ToolModeStatic  ToolMode = "static"
	ToolModeDynamic ToolMode = "dynamic"
)

// McpInputs contains context for MCP request execution.
// This type is exported for use by internal clients (e.g., agent workflows).
type McpInputs struct {
	ProjectID        uuid.UUID
	Toolset          string
	Environment      string
	McpEnvVariables  map[string]string
	OauthTokenInputs []OauthTokenInputs
	Authenticated    bool
	SessionID        string
	ChatID           string
	Mode             ToolMode
	UserID           string
	ExternalUserID   string
	APIKeyID         string
}

// OauthTokenInputs contains OAuth token information for MCP requests.
type OauthTokenInputs struct {
	SecurityKeys []string // can be empty if a single token applies to the whole server
	Token        string
}

// ToolListResult represents the result of listing tools from an MCP server.
type ToolListResult struct {
	Tools []ToolListEntry
}

// ToolListEntry represents a single tool in the tool list.
type ToolListEntry struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	Annotations *conv.ToolAnnotations
	Meta        map[string]any
}

// ToolCallResult represents the result of calling a tool.
type ToolCallResult struct {
	Content []ContentChunk
	IsError bool
}

// ContentChunk represents one piece of tool output.
type ContentChunk struct {
	Type     string // "text", "image", "audio", "resource"
	Text     string
	Data     string // base64 for binary content
	MimeType string
}

// Convert exported McpInputs to internal mcpInputs
func (m *McpInputs) toInternal() *mcpInputs {
	oauthInputs := make([]oauthTokenInputs, len(m.OauthTokenInputs))
	for i, ot := range m.OauthTokenInputs {
		oauthInputs[i] = oauthTokenInputs{
			securityKeys:          ot.SecurityKeys,
			remoteSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			Token:                 ot.Token,
			shared:                false,
			presented:             false,
			grant:                 noGrant(),
		}
	}

	return &mcpInputs{
		request:          nil,
		projectID:        m.ProjectID,
		organizationID:   "",
		toolset:          m.Toolset,
		environment:      m.Environment,
		environmentID:    uuid.Nil,
		mcpEnvVariables:  m.McpEnvVariables,
		oauthTokenInputs: oauthInputs,
		authenticated:    m.Authenticated,
		sessionID:        m.SessionID,
		chatID:           m.ChatID,
		mode:             m.Mode,
		userID:           m.UserID,
		externalUserID:   m.ExternalUserID,
		apiKeyID:         m.APIKeyID,
		// Internal clients (agent workflows) always use the project-default
		// variation group, never filter by tag, have no fronting mcp_servers
		// row to record, and carry no HTTP request to declare a protocol
		// version, so they resolve to the unversioned default.
		toolVariationsGroupID: nil,
		mcpServerID:           nil,
		mcpEndpointID:         nil,
		attributionServerID:   nil,
		feedbackToolEnabled:   false,
		wrapperRBACResourceID: "",
		wrapperIsPublic:       nil,
		metaMcpServerID:       "",
		// An internal caller never handshaked as an MCP client. Scoping it
		// somewhere no handshake can be stored keeps it from resolving the
		// record some real client wrote for the same toolset and session,
		// which would attribute an agent-workflow call to that client.
		clientInfoScope:          internalClientInfoScope,
		serverIdentity:           serverInfoHostedToolset,
		toolsetID:                uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		toolsetIsPublic:          nil,
		tags:                     nil,
		protocolVersion:          mcpversions.Resolve("", mcpversions.SupportedHostedToolset()),
		identityCoverageRecorded: false,
		toolSelection:            nil,
		skillsOverMCP:            nil,
		upstreamRejection:        mcpconnectionattempts.Code{},
		backendAnswered:          false,
		resultSucceeded:          false,
	}
}
