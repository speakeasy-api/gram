import { createFileRoute, Outlet } from "@tanstack/react-router";

import { candidatesSearch } from "@/pages/ai-clients/candidatesSearch";

// A layout, so the queue and a candidate page share the crumb and the queue's
// filters in the address.
export const Route = createFileRoute("/ai-clients/review")({
  component: Outlet,
  validateSearch: candidatesSearch,
  staticData: { crumb: "Client review queue" },
});
