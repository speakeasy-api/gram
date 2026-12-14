package mcpservers

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionbindings "github.com/speakeasy-api/gram/server/internal/usersessions/bindings"
	"github.com/speakeasy-api/gram/server/internal/usersessions/serverissuer"
)

// MCPServerTransactionInput contains the server-owned values needed to create
// an MCP server in a caller-owned transaction. Callers select and authorize the
// backing resource before entering this shared creation command.
type MCPServerTransactionInput struct {
	OrganizationID        string
	ProjectID             uuid.UUID
	ActorUserID           string
	ActorEmail            *string
	Name                  string
	Visibility            string
	NetworkAccessMode     networkaccess.Mode
	EnvironmentID         uuid.NullUUID
	UserSessionIssuerID   uuid.NullUUID
	RemoteMCPServerID     uuid.NullUUID
	TunneledMCPServerID   uuid.NullUUID
	ToolsetID             uuid.NullUUID
	UnproxiedMCPServerID  uuid.NullUUID
	ToolVariationsGroupID uuid.NullUUID
}

// ErrServerReferenceOutsideProject marks a create that named a backend,
// environment or variation group belonging to another project. The foreign
// keys only enforce existence, not tenancy, so this check is what keeps a
// server and the toolset behind it in the same project.
var ErrServerReferenceOutsideProject = errors.New("mcp server reference is not in this project")

// CreateProjectMCPServerInTransaction is the project-checked entry point for
// every caller that creates a server from caller-supplied references: the
// management API's createMcpServer and the Platform MCP's server authoring. It
// refuses a reference outside input.ProjectID before creating anything, so
// neither caller can produce a server in one project fronting a toolset in
// another.
func CreateProjectMCPServerInTransaction(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, input MCPServerTransactionInput) (repo.McpServer, error) {
	return createProjectMCPServerInTransaction(ctx, tx, auditLogger, input, false)
}

func createProjectMCPServerInTransaction(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, input MCPServerTransactionInput, scopeLocked bool) (repo.McpServer, error) {
	// Checked before the ownership queries, which would otherwise dereference
	// a nil transaction before the delegate's own guard runs.
	if tx == nil || auditLogger == nil || input.ProjectID == uuid.Nil || input.Name == "" || input.Visibility == "" {
		return repo.McpServer{}, fmt.Errorf("invalid MCP server transaction input")
	}
	ids := serverIDs{
		EnvironmentID:         input.EnvironmentID,
		UserSessionIssuerID:   input.UserSessionIssuerID,
		RemoteMcpServerID:     input.RemoteMCPServerID,
		TunneledMcpServerID:   input.TunneledMCPServerID,
		ToolsetID:             input.ToolsetID,
		UnproxiedMcpServerID:  input.UnproxiedMCPServerID,
		ToolVariationsGroupID: input.ToolVariationsGroupID,
	}
	if err := validateServerBackendExclusivity(ids); err != nil {
		return repo.McpServer{}, fmt.Errorf("validate MCP server backend: %w", err)
	}
	if err := verifyServerReferenceOwnership(ctx, tx, input.ProjectID, ids); err != nil {
		return repo.McpServer{}, err
	}
	// The organization may block public servers that use stored secrets. This
	// runs after the ownership check, so a toolset from another project is
	// refused before anything about it is read.
	if input.Visibility == VisibilityPublic && input.ToolsetID.Valid {
		if err := publicsecrets.CheckPublishable(ctx, tx, input.OrganizationID, input.ProjectID, input.ToolsetID.UUID); err != nil {
			return repo.McpServer{}, err //nolint:wrapcheck // oops errors pass through.
		}
	}
	if scopeLocked {
		return createMCPServerInLockedTransaction(ctx, tx, auditLogger, input)
	}
	return CreateMCPServerInTransaction(ctx, tx, auditLogger, input)
}

// CreateMCPServerInTransaction creates the MCP server, its required lifetime
// issuer, and its audit event together. Both the resource-level MCP-server
// workflow and remote provisioning use this command so those invariants cannot
// drift.
func CreateMCPServerInTransaction(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, input MCPServerTransactionInput) (repo.McpServer, error) {
	if tx == nil || auditLogger == nil || input.ProjectID == uuid.Nil || input.Name == "" || input.Visibility == "" {
		return repo.McpServer{}, fmt.Errorf("invalid MCP server transaction input")
	}

	if err := authclientbackfill.LockEMAWriterScope(ctx, tx, input.OrganizationID, []uuid.UUID{input.ProjectID}); err != nil {
		return repo.McpServer{}, fmt.Errorf("lock server creation scope: %w", err)
	}
	return createMCPServerInLockedTransaction(ctx, tx, auditLogger, input)
}

// createMCPServerInLockedTransaction requires the complete writer scope before any mutation.
func createMCPServerInLockedTransaction(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, input MCPServerTransactionInput) (repo.McpServer, error) {
	// Before the server row exists, so the source's liveness and ownership are
	// settled under its row lock and the auth client sync below has that lock
	// ahead of any server lock.
	sources := credentialSourcesOf([]uuid.NullUUID{input.RemoteMCPServerID}, []uuid.NullUUID{input.TunneledMCPServerID})
	if err := verifyLiveCredentialSources(ctx, tx, input.ProjectID, sources); err != nil {
		return repo.McpServer{}, err
	}
	// The organization may block public servers that use stored secrets. A
	// remote server's stored credential headers count, so this runs once the
	// remote server is known to belong to the project.
	if input.Visibility == VisibilityPublic && input.RemoteMCPServerID.Valid {
		if err := publicsecrets.CheckRemotePublishable(ctx, tx, input.OrganizationID, input.ProjectID, input.RemoteMCPServerID.UUID); err != nil {
			return repo.McpServer{}, err //nolint:wrapcheck // oops errors pass through.
		}
	}

	if input.RemoteMCPServerID.Valid && input.Visibility != VisibilityDisabled {
		source, err := remotemcprepo.New(tx).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{ID: input.RemoteMCPServerID.UUID, ProjectID: input.ProjectID})
		if err != nil {
			return repo.McpServer{}, fmt.Errorf("load remote source before enabling: %w", err)
		}
		if isPendingProviderSetupURL(source.Url) {
			return repo.McpServer{}, errProviderSetupPending
		}
	}

	serverID, err := uuid.NewV7()
	if err != nil {
		return repo.McpServer{}, fmt.Errorf("generate MCP server ID: %w", err)
	}
	slug, err := computeServerSlug(input.Name, serverID)
	if err != nil {
		return repo.McpServer{}, fmt.Errorf("compute MCP server slug: %w", err)
	}

	// A remote or tunneled server always signs in. With no issuer named it
	// takes the organization's MCP sign-in, and is refused when the
	// organization has none or several.
	issuerID := input.UserSessionIssuerID
	if !issuerID.Valid && (input.RemoteMCPServerID.Valid || input.TunneledMCPServerID.Valid) {
		defaultID, err := serverissuer.OrganizationDefault(ctx, tx, input.OrganizationID)
		if err != nil {
			return repo.McpServer{}, fmt.Errorf("resolve default MCP server issuer: %w", err)
		}
		issuerID = uuid.NullUUID{UUID: defaultID, Valid: true}
	}
	if issuerID.Valid {
		if _, err := usersessionbindings.ValidateAndLock(ctx, tx, issuerID.UUID, input.ProjectID, input.OrganizationID); err != nil {
			return repo.McpServer{}, fmt.Errorf("validate selected inbound session issuer: %w", err)
		}
	}

	mode := input.NetworkAccessMode
	if mode == "" {
		mode = networkaccess.ModePublicOnly
	}
	if _, err := networkaccess.Parse(string(mode)); err != nil {
		return repo.McpServer{}, fmt.Errorf("validate MCP server network access mode: %w", err)
	}

	server, err := repo.New(tx).CreateMCPServer(ctx, repo.CreateMCPServerParams{
		ID:                    serverID,
		ProjectID:             input.ProjectID,
		Name:                  conv.ToPGText(input.Name),
		Slug:                  conv.ToPGText(slug),
		EnvironmentID:         input.EnvironmentID,
		UserSessionIssuerID:   issuerID,
		RemoteMcpServerID:     input.RemoteMCPServerID,
		TunneledMcpServerID:   input.TunneledMCPServerID,
		ToolsetID:             input.ToolsetID,
		UnproxiedMcpServerID:  input.UnproxiedMCPServerID,
		ToolVariationsGroupID: input.ToolVariationsGroupID,
		Visibility:            input.Visibility,
		NetworkAccessMode:     networkaccess.Storage(mode),
	})
	if err != nil {
		return repo.McpServer{}, fmt.Errorf("create MCP server: %w", err)
	}
	if err := auditLogger.LogMcpServerCreate(ctx, tx, audit.LogMcpServerCreateEvent{
		OrganizationID:   input.OrganizationID,
		ProjectID:        input.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, input.ActorUserID),
		ActorDisplayName: input.ActorEmail,
		ActorSlug:        nil,
		McpServerURN:     urn.NewMcpServer(server.ID),
		McpServerName:    input.Name,
		McpServerSlug:    slug,
	}); err != nil {
		return repo.McpServer{}, fmt.Errorf("audit MCP server creation: %w", err)
	}

	// Refresh the routing copy without treating an inbound issuer as an
	// instruction to offer every registration historically bound to it.
	if issuerID.Valid {
		if _, err := repo.New(tx).ResyncMCPServerRemoteSessionIssuers(ctx, repo.ResyncMCPServerRemoteSessionIssuersParams{
			UserSessionIssuerIds: []uuid.UUID{issuerID.UUID}, OrganizationID: input.OrganizationID, ProjectID: input.ProjectID,
		}); err != nil {
			return repo.McpServer{}, fmt.Errorf("derive server outbound issuer: %w", err)
		}
		server, err = repo.New(tx).GetMCPServerByIDAndProjectID(ctx, repo.GetMCPServerByIDAndProjectIDParams{ID: server.ID, ProjectID: input.ProjectID})
		if err != nil {
			return repo.McpServer{}, fmt.Errorf("reload server outbound issuer: %w", err)
		}
	}

	// A source's credential headers are usually set up before any server
	// fronts them, so offer their auth clients from this server as it appears.
	if err := authclientbackfill.SyncEMAServers(ctx, tx, input.OrganizationID, []uuid.UUID{server.ID}); err != nil {
		return repo.McpServer{}, fmt.Errorf("sync server EMA clients: %w", err)
	}
	if err := syncCredentialSources(ctx, tx, input.OrganizationID, sources); err != nil {
		return repo.McpServer{}, err
	}

	return server, nil
}
