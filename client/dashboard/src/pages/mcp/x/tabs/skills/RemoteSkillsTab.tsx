import { Alert } from "@/components/ui/Alert";
import { mcpServerTabHref } from "@/pages/mcp/x/MCPServerDetailsRouting";
import {
  ServedSkillsSection,
  SkillsOverMcpTabRoute,
} from "@/pages/skills/ServedSkillsSection";
import { useRoutes } from "@/routes";
import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import { Navigate } from "react-router";

/**
 * The Skills tab of a remote or tunneled MCP server, behind the same gate as
 * the hosted server's tab. Only servers proxied to an upstream have the tab;
 * any other server, or a direct link with the flag off, lands on the overview.
 */
export function RemoteSkillsTabRoute({
  mcpServer,
  mcpServerSlug,
}: {
  mcpServer: Pick<
    McpServer,
    "id" | "name" | "remoteMcpServerId" | "tunneledMcpServerId" | "visibility"
  >;
  mcpServerSlug: string;
}): JSX.Element {
  const routes = useRoutes();
  const overviewHref = mcpServerTabHref(routes, mcpServerSlug, "overview");
  if (!mcpServer.remoteMcpServerId && !mcpServer.tunneledMcpServerId) {
    return <Navigate to={overviewHref} replace />;
  }
  return (
    <SkillsOverMcpTabRoute fallbackHref={overviewHref}>
      <RemoteSkillsTab
        mcpServer={mcpServer}
        tunneled={!mcpServer.remoteMcpServerId}
        publicTunnel={
          !mcpServer.remoteMcpServerId && mcpServer.visibility === "public"
        }
      />
    </SkillsOverMcpTabRoute>
  );
}

/**
 * The skills linked to a remote or tunneled server's mcp_servers row. The
 * server's own URL serves them to signed-in members of the organization next
 * to the upstream's own skills, and so do the gateways that include it. A
 * public tunnel serves anonymous callers, so its URL serves only the
 * upstream's own skills and linked skills reach agents through gateways.
 * Gateways serve linked skills only, not the upstream's own.
 */
export function RemoteSkillsTab({
  mcpServer,
  tunneled = false,
  publicTunnel = false,
}: {
  mcpServer: Pick<McpServer, "id" | "name">;
  tunneled?: boolean;
  publicTunnel?: boolean;
}): JSX.Element {
  const upstream = tunneled ? "tunneled server" : "remote server";
  return (
    <ServedSkillsSection
      target={{ kind: "mcp_server", mcpServerId: mcpServer.id }}
      surfaceName={mcpServer.name || "this server"}
      notice={
        <Alert variant="info" className="mb-4 text-sm">
          {publicTunnel ? (
            <>
              This tunneled server is public, so skills added here are served
              only through gateways that include it, not at its own URL. Its URL
              serves the tunneled server&apos;s own skills, which gateways
              don&apos;t pass through.
            </>
          ) : (
            <>
              Skills added here are served at this server&apos;s URL, next to
              the {upstream}&apos;s own skills, and through gateways that
              include it. Gateways serve only the skills added here, not the{" "}
              {upstream}&apos;s own.
            </>
          )}
        </Alert>
      }
    />
  );
}
