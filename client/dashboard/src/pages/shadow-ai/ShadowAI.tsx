import { useRoutes } from "@/routes";
import { Navigate, Outlet, useLocation, useParams } from "react-router";

export function ShadowAIRoot(): JSX.Element {
  return <Outlet />;
}

// The section root defaults to the MCP overview.
export function ShadowAISectionRedirect(): JSX.Element {
  const routes = useRoutes();
  return <Navigate to={routes.shadowMCP.href()} replace />;
}

// Category index registrations select the AI tab, independent of URL casing.
export function ShadowAICategoryRedirect(): JSX.Element {
  const routes = useRoutes();
  return <Navigate to={`${routes.shadowMCP.href()}?tab=ai`} replace />;
}

// The MCPs index of the section was the approvals queue. Block messages,
// emails and bookmarks carry its path, so it lands on the Shadow MCP page,
// where the queue lives now. Its query and fragment named filters of the old
// page, so they are dropped rather than carried over.
export function ShadowMCPIndexRedirect(): JSX.Element {
  const routes = useRoutes();
  return <Navigate to={routes.shadowMCP.href()} replace />;
}

export function ShadowMCPServerLegacyRedirect(): JSX.Element {
  const routes = useRoutes();
  const location = useLocation();
  const { serverSlug = "" } = useParams<{ serverSlug: string }>();
  return (
    <Navigate
      to={`${routes.shadowAI.mcps.detail.href(serverSlug)}${location.search}${location.hash}`}
      replace
    />
  );
}
