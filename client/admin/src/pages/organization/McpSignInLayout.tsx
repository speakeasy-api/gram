import type { JSX } from "react";
import { Link, Outlet, useParams } from "@tanstack/react-router";

// Each view covers one area of the organization's MCP sign-ins. Add a view
// here, with its route under /organizations/$idOrSlug/mcp-sign-in/, as staff
// controls for another area arrive.
const VIEWS = [
  {
    to: "/organizations/$idOrSlug/mcp-sign-in/client-registration",
    label: "Client registration",
  },
] as const;

// The organization's MCP sign-in views share a title, a description and a row
// of route-backed tabs, so each view keeps its own address.
export function McpSignInLayout(): JSX.Element {
  const { idOrSlug } = useParams({ from: "/organizations/$idOrSlug" });
  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-3">
        <div className="flex max-w-3xl flex-col gap-1">
          <h2 className="text-lg font-semibold">MCP Sign-in</h2>
          <p className="text-muted-foreground text-sm">
            How clients sign in to this organization&apos;s MCP servers, for
            each MCP sign-in the organization owns directly or through its
            projects.
          </p>
        </div>
        <nav aria-label="MCP sign-in views" className="flex gap-4 border-b">
          {VIEWS.map(({ to, label }) => (
            <Link
              key={to}
              to={to}
              params={{ idOrSlug }}
              className="-mb-px border-b-2 pb-2 text-sm font-medium"
              inactiveProps={{
                className:
                  "border-transparent text-muted-foreground hover:text-foreground",
              }}
              activeProps={{
                className: "border-foreground text-foreground",
                "aria-current": "page",
              }}
            >
              {label}
            </Link>
          ))}
        </nav>
      </div>
      <Outlet />
    </div>
  );
}
