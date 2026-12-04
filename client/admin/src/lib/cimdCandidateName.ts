import type { AdminCIMDClientCandidate } from "@gram/admin-client/models/components/admincimdclientcandidate";

type Named = Pick<AdminCIMDClientCandidate, "clientName" | "url">;

export const UNNAMED_CLIENT = "Unnamed client";

export function cimdCandidateHasName(candidate: Named): boolean {
  return !!candidate.clientName?.trim();
}

// The heading and breadcrumb name. A blank name reads as unnamed; the address
// is shown on the page itself.
export function cimdCandidateName(candidate: Named): string {
  return candidate.clientName?.trim() || UNNAMED_CLIENT;
}

// The text of a link in a list, where an unnamed client is told apart by its
// address.
export function cimdCandidateLinkText(candidate: Named): string {
  return candidate.clientName?.trim() || candidate.url;
}
