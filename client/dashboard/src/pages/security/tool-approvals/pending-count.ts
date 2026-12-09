import { useProjectSlugForRequests } from "@/contexts/Sdk";
import type { ListRiskPolicyApprovalsRequest } from "@gram/client/models/operations/listriskpolicyapprovals.js";
import { useRiskListApprovals } from "@gram/client/react-query/riskListApprovals.js";

/** How often an open queue checks for new requests: a held agent is waiting
 *  on someone, so a new request should show without a reload. */
export const QUEUE_REFRESH_MS = 15_000;

/** The most requests one load lists, newest first. */
export const QUEUE_LIMIT = 100;

/**
 * The queue's list request. It names the project the SDK sends, the one in
 * the URL, so the query key differs per project and a cached list (or count)
 * never shows in another project.
 */
export function useApprovalsRequest(
  filter: "pending" | "all",
): ListRiskPolicyApprovalsRequest {
  const gramProject = useProjectSlugForRequests();
  return filter === "pending"
    ? { status: "pending", limit: QUEUE_LIMIT, gramProject }
    : { limit: QUEUE_LIMIT, gramProject };
}

/**
 * How many calls wait for approval, for the tab label: "100+" past one page.
 * Shares the Pending list's query, so the tab and its label never disagree.
 * It is optional, so a failure hides the count rather than the page.
 */
export function usePendingApprovalCount(
  enabled: boolean,
): number | string | undefined {
  const query = useRiskListApprovals(
    useApprovalsRequest("pending"),
    undefined,
    {
      enabled,
      refetchInterval: QUEUE_REFRESH_MS,
      throwOnError: false,
    },
  );
  if (query.isError || !query.data) return undefined;
  if (query.data.nextCursor) return `${QUEUE_LIMIT}+`;
  return query.data.approvals.length;
}
