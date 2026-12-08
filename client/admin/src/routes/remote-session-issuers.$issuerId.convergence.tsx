import { createFileRoute } from "@tanstack/react-router";
import { IssuerConvergence } from "@/pages/authorization-servers/IssuerDetail";
export const Route = createFileRoute(
  "/remote-session-issuers/$issuerId/convergence",
)({ component: IssuerConvergence, staticData: { crumb: "Convergence" } });
