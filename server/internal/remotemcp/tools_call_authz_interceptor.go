package remotemcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

// ToolsCallAuthzInterceptor enforces the per-tool `mcp:connect` RBAC dimension
// check for tools/call invocations against a Remote MCP Server. It is a
// [proxy.ToolsCallRequestInterceptor]: it runs after the generic user-request
// chain and before the request is forwarded upstream. The handler enforces
// the server-level `mcp:connect` grant for private-visibility servers ahead
// of the proxy (see [Service.serveRemoteBackend]); this interceptor is the
// finer per-tool refinement and is therefore only attached for private
// visibility. Public servers bypass server-level RBAC by design, so per-tool
// RBAC is also skipped — see the conditional attach in
// [ProxyManager.BuildTarget].
//
// Calls authorized by tool name alone need no tunnel listing. Otherwise the
// disposition comes from the tool catalog via the injected
// [ToolDispositionResolver]. With a [toolCatalogSync] attached, a tool missing
// from the catalog is looked up on the upstream and recorded before the check
// runs. Without one, it resolves to the empty disposition, leaving the check as
// a pure tool-name match.
type ToolsCallAuthzInterceptor struct {
	authz       *authz.Engine
	resolver    ToolDispositionResolver
	catalog     *toolCatalogSync
	mcpServerID string
	projectID   string
	logger      *slog.Logger
}

var _ proxy.ToolsCallRequestInterceptor = (*ToolsCallAuthzInterceptor)(nil)

// NewToolsCallAuthzInterceptor constructs an interceptor scoped to a single
// Remote MCP Server. Callers build a fresh instance per request so the
// resource ID for the authz check is captured without re-parsing routing
// state. mcpServerID is the mcp_servers row id (NOT the remote_mcp_servers
// id) so the per-tool `mcp:connect` check resolves grants against the same
// resource id the handler's upfront server-level `mcp:connect` check uses,
// keeping per-tool and server-level authorization consistent. projectID is
// the owning project for the mcp_endpoint and is forwarded as a dimension so
// project-scoped grants can match.
func NewToolsCallAuthzInterceptor(authzEngine *authz.Engine, resolver ToolDispositionResolver, mcpServerID, projectID string, logger *slog.Logger) *ToolsCallAuthzInterceptor {
	return &ToolsCallAuthzInterceptor{
		authz:       authzEngine,
		resolver:    resolver,
		catalog:     nil,
		mcpServerID: mcpServerID,
		projectID:   projectID,
		logger:      logger,
	}
}

// Name implements [proxy.ToolsCallRequestInterceptor].
func (i *ToolsCallAuthzInterceptor) Name() string {
	return "tools-call-authz"
}

// InterceptToolsCallRequest implements [proxy.ToolsCallRequestInterceptor].
// It runs the dimensioned `mcp:connect` Require call against the configured
// server ID and the tool name from the request params. Any error from the
// engine — forbidden or otherwise — is surfaced to the user as the JSON-RPC
// rejection envelope; the caller does not silently filter on tools/call (the
// silent-omission semantics are reserved for tools/list parity, which is
// gated on payload mutation support).
//
// The [authz.MCPServerRef] is built from the mcp_servers UUID, which becomes
// the opaque `ResourceID` on the returned [authz.Check]. It is the same
// resource id the handler runs the upfront server-level `mcp:connect` check
// against, so per-tool and server-level enforcement agree on what they are
// authorizing.
func (i *ToolsCallAuthzInterceptor) InterceptToolsCallRequest(ctx context.Context, call *proxy.ToolsCallRequest) error {
	// Defensive: the proxy's typed dispatch (toolsCallRequestFromUserRequest)
	// only constructs a ToolsCallRequest with non-nil Params, so this branch
	// is unreachable in practice. The guard exists so direct callers (tests,
	// future programmatic use) are safe.
	if i.authz == nil || call == nil || call.Params == nil {
		return nil
	}

	server := authz.MCPServer(authz.MCPServerIDFrom(i.mcpServerID), authz.ProjectIDFrom(i.projectID))
	name := strings.TrimSpace(call.Params.Name)
	tunneled := i.catalog != nil && i.catalog.backend.TunneledMCPServerID != ""
	readOnlyRequired := ctx.Value(readOnlyTunnelCallKey{}) == true
	if tunneled && !readOnlyRequired {
		// An unknown disposition cannot satisfy a disposition-specific grant
		// and is covered by any applicable disposition block. Only skip both
		// listings if this exact tool is allowed without annotations.
		check := server.ToolCall(name, "")
		decision, err := i.authz.Decide(authz.WithoutChallenges(ctx), check)
		if err != nil {
			return fmt.Errorf("check tunnel tool access without annotations: %w", err)
		}
		if decision.AllAllowed {
			if err := i.authz.Require(ctx, check); err != nil {
				return fmt.Errorf("authorize remote MCP tool call: %w", mcpaccess.ToolPermissionDenied(err))
			}
			return nil
		}
	}

	disposition, err := i.resolveDisposition(ctx, call)
	if err != nil {
		return fmt.Errorf("resolve remote MCP tool disposition: %w", err)
	}
	if err := i.authz.Require(ctx, server.ToolCall(name, disposition)); err != nil {
		return fmt.Errorf("authorize remote MCP tool call: %w", mcpaccess.ToolPermissionDenied(err))
	}
	if !tunneled {
		return nil
	}

	// The gateway may have read an earlier catalog before dialing this tunnel.
	if readOnlyRequired && disposition != authz.DispositionReadOnly {
		return errTunnelReadOnlyUnverified
	}
	live, err := i.catalog.liveTunnelDisposition(ctx, call)
	if err != nil {
		return err
	}
	if live == disposition {
		return nil
	}
	if readOnlyRequired {
		return errTunnelReadOnlyUnverified
	}
	// Neither an upstream change nor a stored grant alone can expand access.
	if err := i.authz.Require(ctx, server.ToolCall(name, live)); err != nil {
		return fmt.Errorf("authorize live tunnel tool: %w", mcpaccess.ToolPermissionDenied(err))
	}
	return nil
}

func (i *ToolsCallAuthzInterceptor) resolveDisposition(ctx context.Context, call *proxy.ToolsCallRequest) (string, error) {
	if i.catalog != nil {
		disposition, err := i.catalog.callDisposition(ctx, call)
		if errors.Is(err, errToolNotOnUpstream) {
			// The refusal names no tool, so record which one was asked for and
			// under which project the catalog was read. The name is caller
			// supplied, so cap its length.
			i.logger.WarnContext(ctx, "tools/call refused: tool unavailable on this MCP server",
				attr.SlogToolName(truncateRefusedToolName(call.Params.Name)),
				attr.SlogMcpServerID(i.mcpServerID),
				attr.SlogProjectID(i.projectID),
			)
		}
		return disposition, err
	}

	dispositions, err := i.resolver.Dispositions(ctx, i.mcpServerID, i.projectID)
	if err != nil {
		return "", fmt.Errorf("list dispositions: %w", err)
	}
	return dispositions[strings.TrimSpace(call.Params.Name)], nil
}

// maxRefusedToolNameLogLength bounds a caller-supplied tool name in logs.
const maxRefusedToolNameLogLength = 128

func truncateRefusedToolName(name string) string {
	count := 0
	for i := range name {
		if count == maxRefusedToolNameLogLength {
			return name[:i]
		}
		count++
	}
	return name
}
