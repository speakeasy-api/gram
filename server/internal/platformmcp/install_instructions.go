package platformmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
)

type GetMyInstallInstructionsInput struct {
	ProjectSlug string `json:"project_slug,omitempty" jsonschema:"the project's slug, as list_projects returns it; omit it to use the organization's Default project"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	Plugin    string `json:"plugin,omitempty" jsonschema:"exact assigned plugin ID, slug, or name"`
	// MCPID names its own project, so a server added through setup can be
	// named without a find_mcp read, which the ChatGPT catalogue does not have.
	MCPID        string                 `json:"mcp_id,omitempty" jsonschema:"exact MCP server ID: the id find_mcp or get_mcp returns, or the mcp_id setup returned; it names its own project, so the project may be omitted"`
	ClientFamily OnboardingClientFamily `json:"client_family" jsonschema:"client receiving the installation guidance"`
}

type InstallInstruction struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url,omitempty"`
	// Snippet is a command or config the user can paste as-is. It never
	// carries a credential: sign-in happens in the browser.
	Snippet string `json:"snippet,omitempty" jsonschema:"command or configuration to paste as-is, shown verbatim in a code block"`
}

type GetMyInstallInstructionsOutput struct {
	TargetKind   string                 `json:"target_kind"`
	TargetName   string                 `json:"target_name"`
	ClientFamily OnboardingClientFamily `json:"client_family"`
	Supported    bool                   `json:"supported"`
	Instructions []InstallInstruction   `json:"instructions"`
	Fallback     string                 `json:"fallback,omitempty"`
}

var ErrInstallTargetNotFound = errors.New("install target not found")

func (s *PluginsService) GetMyInstallInstructions(ctx context.Context, principal Principal, input GetMyInstallInstructionsInput) (GetMyInstallInstructionsOutput, error) {
	if !s.valid() || s.authorization == nil || !validOnboardingClient(input.ClientFamily) {
		return GetMyInstallInstructionsOutput{}, ErrUnavailable
	}
	targets := 0
	for _, target := range []string{input.Plugin, input.MCPID} {
		if strings.TrimSpace(target) != "" {
			targets++
		}
	}
	if targets != 1 {
		return GetMyInstallInstructionsOutput{}, ErrPluginProjectNotFound
	}
	projectID, err := s.installProjectID(ctx, principal, input)
	if err != nil {
		return GetMyInstallInstructionsOutput{}, err
	}
	if strings.TrimSpace(input.Plugin) != "" {
		plugin, err := s.GetAssignedPlugin(ctx, principal, GetPluginInput{ProjectSlug: "", ProjectID: projectID.String(), Plugin: input.Plugin, MembershipLimit: 0, MembershipCursor: ""})
		if err != nil {
			return GetMyInstallInstructionsOutput{}, err
		}
		return s.pluginInstallInstructions(ctx, principal.OrganizationID, input.ClientFamily, plugin.Plugin.Name)
	}

	if err := s.budget.Allow(ctx, principal); err != nil {
		return GetMyInstallInstructionsOutput{}, err
	}
	mcpID, err := uuid.Parse(strings.TrimSpace(input.MCPID))
	if err != nil {
		return GetMyInstallInstructionsOutput{}, ErrInstallTargetNotFound
	}
	row, err := platformrepo.New(s.db).GetPlatformMCPInstallTarget(ctx, platformrepo.GetPlatformMCPInstallTargetParams{
		OrganizationID: principal.OrganizationID,
		McpServerID:    mcpID,
		ProjectID:      projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return GetMyInstallInstructionsOutput{}, ErrInstallTargetNotFound
	}
	if err != nil {
		return GetMyInstallInstructionsOutput{}, fmt.Errorf("get installable platform mcp server: %w", err)
	}
	if err := s.authorization.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(mcpID), authz.ProjectIDOf(projectID)).Connect()); err != nil {
		if isAuthorizationDenied(err) {
			return GetMyInstallInstructionsOutput{}, ErrInstallTargetNotFound
		}
		return GetMyInstallInstructionsOutput{}, err
	}
	name := row.Name.String
	if name == "" {
		name = row.Slug.String
	}
	private, err := s.privateMCPAddress(ctx, principal.OrganizationID, projectID, mcpID, row.NetworkAccessMode)
	if err != nil {
		return GetMyInstallInstructionsOutput{}, err
	}
	if private.privateOnly {
		return privateMCPInstallInstructions(input.ClientFamily, name, private), nil
	}
	return s.standaloneMCPInstallInstructions(ctx, principal.OrganizationID, input.ClientFamily, name, row.EndpointSlug)
}

// memberLinkBases returns the server and dashboard base URLs of links given to
// a member of organizationID, as organizationBaseURLs chooses them. The stored
// default host is optional: when reading it fails, links fall back to the
// request's platform host or the configured URLs.
func (s *PluginsService) memberLinkBases(ctx context.Context, organizationID string) (serverURL, dashboardURL *url.URL) {
	defaultHost := pgtype.Text{String: "", Valid: false}
	if s.orgHosts != nil && storedHostApplies(ctx) {
		org, err := organizationsrepo.New(s.db).GetOrganizationMetadata(ctx, organizationID)
		if err != nil {
			s.orgHostsLogger.WarnContext(ctx, "read organization default host for member links", attr.SlogError(err))
		} else {
			defaultHost = org.DefaultHost
		}
	}
	return organizationBaseURLs(ctx, s.orgHosts, defaultHost, s.serverURL, s.dashboardURL)
}

// installProjectID parses the named project ID, or resolves the organization's
// default project when none is named.
func (s *PluginsService) installProjectID(ctx context.Context, principal Principal, input GetMyInstallInstructionsInput) (uuid.UUID, error) {
	projectID := strings.TrimSpace(input.ProjectID)
	if projectID != "" {
		parsed, err := uuid.Parse(projectID)
		if err != nil {
			return uuid.Nil, ErrPluginProjectNotFound
		}
		return parsed, nil
	}
	// An MCP server belongs to one project, so naming it is enough even in a
	// project other than the default one.
	if mcpID := strings.TrimSpace(input.MCPID); mcpID != "" {
		parsed, err := uuid.Parse(mcpID)
		if err != nil {
			return uuid.Nil, ErrInstallTargetNotFound
		}
		project, err := platformrepo.New(s.db).GetPlatformMCPServerProject(ctx, platformrepo.GetPlatformMCPServerProjectParams{
			OrganizationID: principal.OrganizationID,
			McpServerID:    parsed,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrInstallTargetNotFound
		}
		if err != nil {
			return uuid.Nil, fmt.Errorf("resolve platform mcp install server project: %w", err)
		}
		return project, nil
	}
	row, err := platformrepo.New(s.db).ResolvePlatformMCPProjectBySlug(ctx, platformrepo.ResolvePlatformMCPProjectBySlugParams{
		OrganizationID: principal.OrganizationID,
		Slug:           defaultProjectSlug,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrDefaultProjectNotFound
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("resolve platform mcp install default project: %w", err)
	}
	return row.ID, nil
}

func (s *PluginsService) pluginInstallInstructions(ctx context.Context, organizationID string, client OnboardingClientFamily, name string) (GetMyInstallInstructionsOutput, error) {
	deviceAgentURL := ""
	if authCtx, ok := contextvalues.GetAuthContext(ctx); ok && authCtx != nil && authCtx.ActiveOrganizationID == organizationID && authCtx.OrganizationSlug != "" {
		if _, dashboardURL := s.memberLinkBases(ctx, organizationID); dashboardURL != nil {
			deviceAgentURL = dashboardURL.JoinPath(authCtx.OrganizationSlug, "device-agent").String()
		}
	}
	output := GetMyInstallInstructionsOutput{
		TargetKind: "plugin", TargetName: name, ClientFamily: client,
		Supported: true, Instructions: []InstallInstruction{
			{Title: "Use the Speakeasy device agent", Description: "Assigned published plugins are delivered through the Speakeasy device agent. Installation never grants MCP access by itself.", URL: deviceAgentURL, Snippet: ""},
			{Title: "Refresh your AI client", Description: "After the device agent syncs, restart or reload your AI client so it discovers the assigned plugin.", URL: "", Snippet: ""},
		},
		Fallback: "",
	}
	if client == OnboardingClientClaudeCowork || client == OnboardingClientOther {
		output.Supported = false
		output.Instructions = []InstallInstruction{}
		output.Fallback = "This client does not support the assigned-plugin delivery path. Ask an organization administrator for a supported installation option."
	}
	return output, nil
}

func (s *PluginsService) standaloneMCPInstallInstructions(ctx context.Context, organizationID string, client OnboardingClientFamily, name, slug string) (GetMyInstallInstructionsOutput, error) {
	// The slug goes into shell commands and config snippets. The API enforces
	// this pattern, but the database does not, so check it again here.
	if !installSlugPattern.MatchString(slug) || s.serverURL == nil {
		return unavailableMCPInstallInstructions(client, name, "This MCP server does not have a public installation endpoint. Use the dashboard or ask an organization administrator for the supported setup path."), nil
	}
	serverURL, _ := s.memberLinkBases(ctx, organizationID)
	return endpointMCPInstallInstructions(client, name, slug, serverURL.JoinPath("mcp", slug).String()), nil
}

// privateMCPInstallInstructions installs a private-only server from its
// private network address, which the public host would refuse.
func privateMCPInstallInstructions(client OnboardingClientFamily, name string, address privateMCPAddress) GetMyInstallInstructionsOutput {
	if address.url == "" || !installSlugPattern.MatchString(address.endpointSlug) {
		return unavailableMCPInstallInstructions(client, name, "This MCP server is only reachable on your organization's private network, and it has no private address yet. Ask an organization administrator to set one up.")
	}
	output := endpointMCPInstallInstructions(client, name, address.endpointSlug, address.url)
	if output.Supported {
		reach := InstallInstruction{Title: "Use a device on your private network", Description: "This server is only reachable on your organization's private network. Run the client and its browser sign-in on a device connected to that network.", URL: "", Snippet: ""}
		output.Instructions = append([]InstallInstruction{reach}, output.Instructions...)
	}
	return output
}

func unavailableMCPInstallInstructions(client OnboardingClientFamily, name, fallback string) GetMyInstallInstructionsOutput {
	return GetMyInstallInstructionsOutput{
		TargetKind: "mcp", TargetName: name, ClientFamily: client,
		Supported: false, Instructions: []InstallInstruction{}, Fallback: fallback,
	}
}

func endpointMCPInstallInstructions(client OnboardingClientFamily, name, slug, endpoint string) GetMyInstallInstructionsOutput {
	output := unavailableMCPInstallInstructions(client, name, "")
	// The slug also names the server in commands, where a leading "-" would
	// read as a flag.
	if !installKeyPattern.MatchString(slug) {
		slug = "mcp" + slug
	}
	switch client {
	case OnboardingClientClaudeCode, OnboardingClientClaudeCowork, OnboardingClientCodex, OnboardingClientCursor, OnboardingClientOpencode, OnboardingClientVibe, OnboardingClientOther:
		output.Supported = true
		signIn := InstallInstruction{Title: "Complete sign-in", Description: "Finish the browser authorization flow, then return to the client and retry the connection.", URL: "", Snippet: ""}
		if client == OnboardingClientVibe {
			// Vibe starts the browser OAuth flow from inside the client, not
			// from a terminal command.
			signIn = InstallInstruction{Title: "Sign in from Vibe", Description: "Run this inside Vibe to open the browser sign-in flow, then retry the connection.", URL: "", Snippet: "/mcp login " + slug}
		}
		output.Instructions = append(clientInstallSteps(client, slug, endpoint), signIn)
	default:
		output.Fallback = "This client does not have reviewed installation guidance. Add the server as a remote Streamable HTTP MCP only if the client supports browser OAuth."
	}
	return output
}

var installSlugPattern = regexp.MustCompile(constants.SlugPattern)

var installKeyPattern = regexp.MustCompile(`^[a-z0-9]`)

// clientInstallSteps returns the shortest working way to add one remote MCP
// endpoint in a client: a one-click link where the client has one, and a
// command or config to paste otherwise. key names the server in the client's
// config and must be a URL-safe slug.
func clientInstallSteps(client OnboardingClientFamily, key, endpoint string) []InstallInstruction {
	addEndpoint := InstallInstruction{Title: "Add a remote Streamable HTTP MCP server", Description: "Add this endpoint in your client's MCP settings. The client will open browser sign-in when it first connects.", URL: endpoint, Snippet: ""}
	switch client {
	case OnboardingClientCursor:
		config := base64.StdEncoding.EncodeToString(mustJSON(map[string]string{"url": endpoint}))
		link := "cursor://anysphere.cursor-deeplink/mcp/install?" + url.Values{"name": {key}, "config": {config}}.Encode()
		return []InstallInstruction{
			{Title: "Install in Cursor", Description: "Open this link to add the server to Cursor in one step.", URL: link, Snippet: ""},
			{Title: "Or add it to ~/.cursor/mcp.json", Description: "Merge this into the mcpServers object of your Cursor MCP config.", URL: endpoint, Snippet: string(mustJSONIndent(map[string]any{"mcpServers": map[string]any{key: map[string]string{"url": endpoint}}}))},
		}
	case OnboardingClientClaudeCode:
		return []InstallInstruction{
			{Title: "Add it with the Claude Code CLI", Description: "Run this in a terminal, then run /mcp in Claude Code to sign in.", URL: endpoint, Snippet: fmt.Sprintf("claude mcp add --transport http %s %s", key, endpoint)},
		}
	case OnboardingClientCodex:
		return []InstallInstruction{
			{Title: "Add it to ~/.codex/config.toml", Description: "Add this block, then run the login command to sign in.", URL: endpoint, Snippet: fmt.Sprintf("[mcp_servers.%s]\nurl = %q", key, endpoint)},
			{Title: "Sign in from Codex", Description: "Run this in a terminal to open browser sign-in.", URL: "", Snippet: "codex mcp login " + key},
		}
	case OnboardingClientOpencode:
		return []InstallInstruction{
			{Title: "Add it to opencode.json", Description: "Merge this into the mcp object of your OpenCode config.", URL: endpoint, Snippet: string(mustJSONIndent(map[string]any{"mcp": map[string]any{key: map[string]any{"type": "remote", "url": endpoint, "enabled": true}}}))},
		}
	case OnboardingClientVibe:
		// `vibe mcp add` writes the [[mcp_servers]] entry together with its
		// [mcp_servers.auth] table (type = "oauth", scopes = []). A hand-written
		// config block has no auth table, so Vibe treats the server as static
		// and a Speakeasy-hosted server fails with "authentication was rejected"
		// instead of starting the browser sign-in flow. Sign-in then runs as
		// the /mcp login slash command (see the appended step).
		return []InstallInstruction{
			{Title: "Add it with the Vibe CLI", Description: "Run this in a terminal. It registers the server with OAuth auth in ~/.vibe/config.toml.", URL: endpoint, Snippet: fmt.Sprintf("vibe mcp add %s --url %s", key, endpoint)},
		}
	case OnboardingClientOther:
		addEndpoint.Snippet = string(mustJSONIndent(map[string]any{"mcpServers": map[string]any{key: map[string]string{"url": endpoint}}}))
		addEndpoint.Description = "Add this endpoint in your client's MCP settings. Many clients accept this JSON shape. The client will open browser sign-in when it first connects."
		return []InstallInstruction{addEndpoint}
	default:
		return []InstallInstruction{addEndpoint}
	}
}

// mustJSONIndent encodes an install config built from strings and maps, which
// cannot fail to encode.
func mustJSONIndent(value any) []byte {
	payload, _ := json.MarshalIndent(value, "", "  ")
	return payload
}

// OnboardingClientFamily names an agent the install instructions cover.
type OnboardingClientFamily string

const (
	OnboardingClientClaudeCode   OnboardingClientFamily = "claude_code"
	OnboardingClientClaudeCowork OnboardingClientFamily = "claude_cowork"
	OnboardingClientCodex        OnboardingClientFamily = "codex"
	OnboardingClientCursor       OnboardingClientFamily = "cursor"
	OnboardingClientOpencode     OnboardingClientFamily = "opencode"
	// Mistral Vibe. It consumes the portable Agent Plugins 1.0 package the
	// device agent unpacks into ~/.vibe/plugins/<slug>/ and registers remote
	// MCP servers as [[mcp_servers]] in ~/.vibe/config.toml.
	OnboardingClientVibe OnboardingClientFamily = "vibe"
	// Any agent outside the certified set. It has no plugin package, so its
	// walkthrough offers the remote MCP configuration only.
	OnboardingClientOther OnboardingClientFamily = "other"
)

func validOnboardingClient(client OnboardingClientFamily) bool {
	switch client {
	case OnboardingClientClaudeCode, OnboardingClientClaudeCowork, OnboardingClientCodex, OnboardingClientCursor, OnboardingClientOpencode, OnboardingClientVibe, OnboardingClientOther:
		return true
	default:
		return false
	}
}
