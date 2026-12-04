import { createFileRoute } from "@tanstack/react-router";

import { cimdCandidateNameKey } from "@/lib/adminQueries";
import { CandidateDetail } from "@/pages/ai-clients/CandidateDetail";

export const Route = createFileRoute("/ai-clients/review/$candidateId")({
  component: CandidateDetail,
  staticData: {
    crumb: ({ candidateId }) =>
      candidateId ? { queryKey: cimdCandidateNameKey(candidateId) } : undefined,
  },
});
