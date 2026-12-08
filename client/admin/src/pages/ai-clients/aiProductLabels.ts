import type { AdminAIProductDocument } from "@gram/admin-client/models/components/adminaiproductdocument";

import { badgeTone } from "@/lib/badgeTone";

const CATEGORY_LABELS = new Map<string, string>(
  Object.entries({
    harness: "Coding agent",
    assistant: "Assistant",
    local_model: "Local model",
  }),
);

export function categoryLabel(category: string | undefined): string {
  if (!category) return "None (MCP sign-in only)";
  return CATEGORY_LABELS.get(category) ?? category;
}

// Rows with no author came from the built-in list through the startup seed.
export const BUILT_IN_SOURCE = "Added by the built-in list";

export function staffLabel(subject: string): string {
  return `Staff ID ${subject}`;
}

export function sourceLabel(createdBy: string | undefined): string {
  return createdBy ? `Added by ${staffLabel(createdBy)}` : BUILT_IN_SOURCE;
}

// The reasons the CIMD validator records when it rejects a CIMD.
const CHECK_FAILURES = new Map<string, string>(
  Object.entries({
    client_id_too_long: "client_id is too long",
    client_id_scheme: "client_id is not an https URL",
    client_id_fragment: "client_id has a fragment",
    client_id_unparseable: "client_id is not a valid URL",
    client_id_userinfo: "client_id contains a user name or password",
    client_id_missing_host: "client_id has no host",
    client_id_missing_path: "client_id has no path",
    client_id_dot_segments: "client_id has . or .. in its path",
    client_id_mismatch: "CIMD names a different client_id",
    missing_client_name: "CIMD has no client_name",
    client_name_too_long: "client_name is too long",
    invalid_auth_method: "token_endpoint_auth_method is not allowed",
    contains_secret:
      "CIMD contains client_secret or client_secret_expires_at, which are not allowed",
    jwks_invalid: "jwks is not a valid JWK Set",
    jwks_private_key: "jwks contains a private key",
    jwks_symmetric_key: "jwks contains a symmetric key",
    jwks_uri_invalid: "jwks_uri is not a valid https URL",
    jwks_no_signing_key: "jwks has no signing key",
    key_source_missing: "private_key_jwt CIMD has no jwks or jwks_uri",
    key_source_ambiguous: "CIMD has both jwks and jwks_uri",
    missing_redirect_uris: "CIMD has no redirect_uris",
    too_many_redirect_uris: "CIMD has too many redirect_uris",
    redirect_uri_too_long: "A redirect_uri is too long",
    redirect_uri_invalid: "A redirect_uri is not valid",
    redirect_uri_scheme: "A redirect_uri uses a scheme that is not allowed",
  }),
);

export function checkFailureLabel(code: string): string | undefined {
  return CHECK_FAILURES.get(code);
}

const UTC_DATE_TIME = new Intl.DateTimeFormat("en-US", {
  dateStyle: "medium",
  timeStyle: "short",
  timeZone: "UTC",
});

// Read in UTC, so two staff members in two zones read the same time.
export function formatTimestamp(date: Date): string {
  return Number.isNaN(date.getTime())
    ? "-"
    : `${UTC_DATE_TIME.format(date)} UTC`;
}

export type Verification = {
  label: string;
  tone: string;
  reason?: string;
  code?: string;
  checkedAt?: Date;
};

export function verificationState(
  document: Pick<AdminAIProductDocument, "verifiedAt" | "verificationError">,
): Verification {
  if (document.verificationError) {
    return {
      label: "Check failed",
      tone: badgeTone.warning,
      reason: checkFailureLabel(document.verificationError),
      code: document.verificationError,
      checkedAt: document.verifiedAt ?? undefined,
    };
  }
  if (document.verifiedAt) {
    return {
      label: "Checked",
      tone: badgeTone.success,
      checkedAt: document.verifiedAt,
    };
  }
  return { label: "Not checked", tone: badgeTone.neutral };
}

// One entry per line; blank lines are dropped.
export function lines(text: string): string[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
}
