import { createFileRoute } from "@tanstack/react-router";

import { ClientRegistrationRoute } from "@/pages/organization/ClientRegistration";

export const Route = createFileRoute(
  "/organizations/$idOrSlug/mcp-sign-in/client-registration",
)({
  component: ClientRegistrationRoute,
  staticData: { crumb: "Client registration" },
});
