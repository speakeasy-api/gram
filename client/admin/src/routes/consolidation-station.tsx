import { createFileRoute } from "@tanstack/react-router";
import { ConsolidationStationPage } from "@/pages/consolidation-station/ConsolidationStation";

export const Route = createFileRoute("/consolidation-station")({
  component: ConsolidationStationPage,
  staticData: { crumb: "Consolidation Station" },
});
