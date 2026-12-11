import { useProject } from "@/contexts/Auth";
import { Button } from "@/components/ui/Button";
import { Icon } from "@/components/ui/Icon";
import { useRBAC } from "@/hooks/useRBAC";
import {
  LANDING_VIEW_PARAM,
  SESSIONS_LANDING_VIEW,
} from "@/pages/mcp-sessions/connection-health/flag";
import { useConnectionHealthVisible } from "@/pages/mcp-sessions/connection-health/visible";
import { useRoutes } from "@/routes";

/** Link to the active project’s session list on the MCP Sign-in page, matching the destination gates. */
export function ViewOrgSessionsButton(): JSX.Element | null {
  const routes = useRoutes();
  const { id: projectId } = useProject();
  const { hasScope } = useRBAC();
  const health = useConnectionHealthVisible();

  if (!hasScope("project:read", projectId)) return null;

  return (
    <routes.mcpSessions.Link
      className="hover:no-underline"
      queryParams={
        // The index drops it when the flag turns out off; a click while the flag
        // loads must not land on Overview.
        health !== "off"
          ? { [LANDING_VIEW_PARAM]: SESSIONS_LANDING_VIEW }
          : undefined
      }
    >
      <Button variant="secondary" size="sm">
        <Button.Text>View all project sessions</Button.Text>
        <Button.RightIcon>
          <Icon name="arrow-right" size="small" />
        </Button.RightIcon>
      </Button>
    </routes.mcpSessions.Link>
  );
}
