import type { JSX } from "react";
import { Link, Outlet, useMatchRoute } from "@tanstack/react-router";

const VIEWS = [
  { to: "/ai-clients/products", label: "AI products" },
  { to: "/ai-clients/review", label: "Client review queue" },
] as const;

// The section's two lists share a title and a row of route-backed tabs, so
// each tab keeps its own address and search. Product and client pages are
// records with their own heading, so they get neither.
export function AIClientsLayout(): JSX.Element {
  const matchRoute = useMatchRoute();
  const onList = VIEWS.some(({ to }) => matchRoute({ to }) !== false);
  if (!onList) return <Outlet />;

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-3">
        <h1 className="text-xl font-semibold">AI clients</h1>
        <nav aria-label="AI client views" className="flex gap-4 border-b">
          {VIEWS.map(({ to, label }) => (
            <Link
              key={to}
              to={to}
              // Reselecting the open tab keeps its filters.
              search={matchRoute({ to }) !== false ? true : undefined}
              activeOptions={{ includeSearch: false }}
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
