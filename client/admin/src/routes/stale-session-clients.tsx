import { createFileRoute } from "@tanstack/react-router";
import { StaleUserSessionClientsPage } from "@/pages/StaleUserSessionClients";

export const Route = createFileRoute("/stale-session-clients")({
  component: StaleUserSessionClientsPage,
  staticData: { crumb: "Stale session clients" },
});
