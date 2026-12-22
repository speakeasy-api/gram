import { renameProjectSegment } from "@/lib/renamedPaths";
import { Navigate, useLocation } from "react-router";

/**
 * Sends `/mcp-sessions/*` and `/remote-identity-providers/*` on to MCP Sign-in
 * and Authorization Servers, keeping the sub-path, query and fragment.
 */
export default function RenamedProjectPageRedirect(): JSX.Element {
  const location = useLocation();
  return (
    <Navigate
      to={`${renameProjectSegment(location.pathname)}${location.search}${location.hash}`}
      replace
    />
  );
}
