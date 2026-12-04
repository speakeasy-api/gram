import { createFileRoute } from "@tanstack/react-router";

import { AIClientsLayout } from "@/pages/ai-clients/AIClientsLayout";

// The section layout for products and the review queue.
export const Route = createFileRoute("/ai-clients")({
  component: AIClientsLayout,
  staticData: { crumb: "AI clients" },
});
