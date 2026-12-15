import { useOrganization, useProject } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { useRoutes } from "@/routes";
import { categoryLabel } from "@/pages/device-agent/ai-scan-target-draft";
import { detectionHref } from "@/pages/shadow-ai/detection-link";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useNavigate } from "react-router";
import type { LauncherCandidate } from "./types";

/** Bounded metadata-only target search, never the full evidence inventory. */
export function useAIDetectionCandidates({
  enabled,
  query: searchQuery,
}: {
  enabled: boolean;
  query: string;
}): LauncherCandidate[] {
  const organization = useOrganization();
  const project = useProject();
  const sdk = useSdkClient();
  const routes = useRoutes();
  const navigate = useNavigate();
  const normalizedQuery = searchQuery.trim();
  const queryLength = Array.from(normalizedQuery).length;
  const searchEnabled = enabled && queryLength >= 1 && queryLength <= 128;
  const query = useQuery({
    queryKey: [
      "command-palette",
      "ai-detections",
      organization.id,
      project.id,
      normalizedQuery,
    ],
    queryFn: ({ signal }) =>
      sdk.access.searchAIDetections({ q: normalizedQuery }, undefined, {
        signal,
      }),
    enabled: searchEnabled,
    refetchOnWindowFocus: false,
    retry: false,
    throwOnError: false,
  });
  return useMemo(() => {
    if (!searchEnabled || query.isPlaceholderData || query.isError) return [];
    return (query.data?.detections ?? []).map(
      (detection): LauncherCandidate => ({
        id: `ai_detection:${detection.category}:${detection.targetId}`,
        kind: "ai_detection",
        aiDetectionSearchQuery: normalizedQuery,
        title: detection.displayName,
        detail: `Shadow AI · ${categoryLabel(detection.category)}`,
        keywords: [
          "shadow ai",
          detection.targetId,
          detection.category,
          categoryLabel(detection.category),
        ],
        verbs: ["open"],
        icon: "eye-off",
        group: "Detected AI Tools",
        run: () => {
          void navigate(detectionHref(routes, detection));
        },
      }),
    );
  }, [
    searchEnabled,
    query.data,
    query.isPlaceholderData,
    query.isError,
    normalizedQuery,
    routes,
    navigate,
  ]);
}
