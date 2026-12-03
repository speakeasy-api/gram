import { getPresetRange, type DateRangePreset } from "@/elements";
import { telemetryGetProjectMetricsSummary } from "@gram/client/funcs/telemetryGetProjectMetricsSummary";
import type { GetMetricsSummaryResult } from "@gram/client/models/components/getmetricssummaryresult.js";
import { unwrapAsync } from "@gram/client/types/fp";

type ActivityClient = Parameters<typeof telemetryGetProjectMetricsSummary>[0];

export type ProjectActivityScope = {
  organization: string;
  project: string;
  preset: DateRangePreset;
};

/**
 * The pre-aggregated metrics summary: a fast way to ask whether a project
 * has any activity, without waiting on the full project overview.
 */
export function buildProjectActivityQuery(
  client: ActivityClient,
  scope: ProjectActivityScope,
): {
  queryKey: readonly [string, string, ProjectActivityScope];
  queryFn: () => Promise<GetMetricsSummaryResult>;
  staleTime: number;
} {
  return {
    // Keyed by preset name: resolved timestamps would never match across mounts.
    queryKey: ["project", "activity", scope],
    queryFn: () => {
      const { from, to } = getPresetRange(scope.preset);
      return unwrapAsync(
        telemetryGetProjectMetricsSummary(client, {
          gramProject: scope.project,
          getProjectMetricsSummaryPayload: { from, to },
        }),
      );
    },
    staleTime: 30_000,
  };
}
