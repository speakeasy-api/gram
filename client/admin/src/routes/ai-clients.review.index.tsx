import { createFileRoute } from "@tanstack/react-router";

import { CandidateList } from "@/pages/ai-clients/CandidateList";

export const Route = createFileRoute("/ai-clients/review/")({
  component: CandidateList,
});
