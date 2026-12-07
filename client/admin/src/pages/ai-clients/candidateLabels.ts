import type {
  AdminCIMDClientCandidate,
  Status,
} from "@gram/admin-client/models/components/admincimdclientcandidate";

import { badgeTone } from "@/lib/badgeTone";

export type CandidateStatus = Status;

const STATUS_LABELS: Record<CandidateStatus, string> = {
  pending: "Waiting for review",
  customer_specific: "Customer-specific",
  dismissed: "Dismissed",
  approved: "Approved",
};

// Tab order.
export const CANDIDATE_STATUSES: readonly CandidateStatus[] = [
  "pending",
  "customer_specific",
  "dismissed",
  "approved",
];

const STATUS_TONES: Record<CandidateStatus, string> = {
  pending: badgeTone.warning,
  approved: badgeTone.success,
  dismissed: badgeTone.neutral,
  customer_specific: badgeTone.neutral,
};

export function statusLabel(status: CandidateStatus): string {
  return STATUS_LABELS[status];
}

export function statusTone(status: CandidateStatus): string {
  return STATUS_TONES[status];
}

export const DELETED_ISSUERS_ONLY = "Only seen by issuers that were deleted.";

// Reach counts live issuers only, so zero means every issuer that saw the
// client has since been deleted.
export function reachSummary(
  candidate: Pick<
    AdminCIMDClientCandidate,
    "organizationCount" | "issuerCount" | "platformWide"
  >,
): string {
  if (candidate.issuerCount === 0) return DELETED_ISSUERS_ONLY;
  const reach = `Seen by ${reachLabel(candidate.organizationCount, candidate.issuerCount)}`;
  return candidate.platformWide
    ? `${reach}, including a shared Speakeasy sign-in.`
    : reach;
}

export function fmtDateTimeUtc(date: Date): string {
  return `${date.toLocaleString(undefined, {
    timeZone: "UTC",
    dateStyle: "medium",
    timeStyle: "short",
  })} UTC`;
}

export function reachLabel(
  organizationCount: number,
  issuerCount: number,
): string {
  const orgs = `${organizationCount} ${organizationCount === 1 ? "organization" : "organizations"}`;
  const issuers = `${issuerCount} ${issuerCount === 1 ? "issuer" : "issuers"}`;
  return `${orgs}, ${issuers}`;
}
