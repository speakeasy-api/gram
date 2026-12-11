import { useOrgRoutes } from "@/routes";
import { Navigate } from "react-router";

/**
 * Legacy route target: Platform MCP setup now lives in headless mode, so the
 * old standalone page redirects there. Its query parameters are dropped:
 * headless mode opens on the agent picker that `setup=1` used to unfold.
 */
export default function PlatformMCPRedirect(): JSX.Element {
  const orgRoutes = useOrgRoutes();
  return <Navigate to={orgRoutes.headless.href()} replace />;
}
