import { createFileRoute } from "@tanstack/react-router";

import { ConnectionProblems } from "@/pages/connection-problems/ConnectionProblems";

export const Route = createFileRoute("/connection-problems")({
  component: ConnectionProblems,
  staticData: { crumb: "Connection problems" },
});
