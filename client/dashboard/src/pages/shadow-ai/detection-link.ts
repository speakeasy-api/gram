import type { useRoutes } from "@/routes";
import type { AIDetection } from "@gram/client/models/components/aidetection.js";
import { matchRoutes } from "react-router";

// Browsers normalize literal and percent-encoded dot path segments. Keep those
// two IDs in the query instead; ordinary IDs retain their existing URLs.
const QUERY_TARGET_SEGMENT = "_";
const DETECTION_DETAIL_ROUTES = ["harnesses", "assistants", "models"].map(
  (category) => ({
    path: `/:orgSlug/projects/:projectSlug/shadow-ai/${category}/:targetId`,
  }),
);

export function detectionTargetId(
  routeTargetId: string,
  searchParams: URLSearchParams,
): string {
  const queryTargetId = searchParams.get("targetId");
  return routeTargetId === QUERY_TARGET_SEGMENT &&
    (queryTargetId === "." || queryTargetId === "..")
    ? queryTargetId
    : routeTargetId;
}

/** Keep detection identifiers inside one route segment, including slashes. */
export function detectionHref(
  routes: ReturnType<typeof useRoutes>,
  detection: Pick<AIDetection, "category" | "targetId">,
): string {
  const route =
    detection.category === "local_model"
      ? routes.shadowAI.models
      : detection.category === "assistant"
        ? routes.shadowAI.assistants
        : routes.shadowAI.harnesses;
  if (detection.targetId === "." || detection.targetId === "..") {
    return `${route.detail.href(QUERY_TARGET_SEGMENT)}?targetId=${detection.targetId}`;
  }
  return route.detail.href(encodeURIComponent(detection.targetId));
}

/** Strip view state from recents, but retain the dot target's route identity. */
export function recentVisitHref(pathname: string, search: string): string {
  const routeTargetId = matchRoutes(DETECTION_DETAIL_ROUTES, pathname)?.[0]
    ?.params.targetId;
  if (routeTargetId === QUERY_TARGET_SEGMENT) {
    const targetId = detectionTargetId(
      routeTargetId,
      new URLSearchParams(search),
    );
    if (targetId !== QUERY_TARGET_SEGMENT) {
      // Equivalent encodings of the placeholder must share a history key.
      const canonicalPath = pathname.replace(/\/[^/]+\/?$/, "/_");
      return `${canonicalPath}?targetId=${targetId}`;
    }
  }
  return pathname;
}
