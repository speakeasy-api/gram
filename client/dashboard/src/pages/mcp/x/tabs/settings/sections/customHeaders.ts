import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { RemoteMcpServerHeader } from "@gram/client/models/components/remotemcpserverheader.js";
import {
  callerHeaderProblem,
  generatesAuthorization,
  headerKey,
  reservedNameProblem,
} from "./authentication/credentialHeaders";

/** One of the server's own headers, as it is being edited. */
export type CustomHeaderDraft = {
  key: string;
  /** Set for a header that is saved on the server. */
  id?: string;
  name: string;
  /** A stored value, or the caller's request header it is copied from. */
  source: "stored" | "forwarded";
  /** The new value. A saved secret starts empty, and empty keeps it. */
  value: string;
  fromHeader: string;
  /** Applies to a stored value only. */
  isSecret: boolean;
  /** The server holds a secret value for this header, which it never returns. */
  hasStoredSecret: boolean;
  isRequired: boolean;
  /** Not edited here; an update that left it out would clear it. */
  description?: string;
};

export type CustomHeaderFields = {
  name: string;
  description?: string;
  isRequired: boolean;
  isSecret: boolean;
  value?: string;
  valueFromRequestHeader?: string;
};

export function customHeaderDraft(
  header: RemoteMcpServerHeader,
): CustomHeaderDraft {
  const forwarded = !!header.valueFromRequestHeader;
  return {
    key: header.id,
    id: header.id,
    name: header.name,
    source: forwarded ? "forwarded" : "stored",
    // A secret comes back redacted, so there is no value to show.
    value: header.isSecret ? "" : (header.value ?? ""),
    fromHeader: header.valueFromRequestHeader ?? "",
    // Switching a copied header to a stored value starts it out secret.
    isSecret: header.isSecret || forwarded,
    hasStoredSecret: header.isSecret && !forwarded,
    isRequired: header.isRequired,
    description: header.description,
  };
}

export function newCustomHeaderDraft(): CustomHeaderDraft {
  return {
    key: crypto.randomUUID(),
    name: "",
    source: "stored",
    value: "",
    fromHeader: "",
    isSecret: true,
    hasStoredSecret: false,
    isRequired: false,
  };
}

/** Whether saving the draft keeps the secret value the server holds. */
export function keepsStoredSecret(draft: CustomHeaderDraft): boolean {
  return (
    draft.source === "stored" &&
    draft.hasStoredSecret &&
    draft.isSecret &&
    !draft.value
  );
}

/** Whether the draft would save the header unchanged. */
export function matchesSaved(
  draft: CustomHeaderDraft,
  header: RemoteMcpServerHeader,
): boolean {
  const next = customHeaderFields(draft);
  const saved = customHeaderFields(customHeaderDraft(header));
  return (
    next.name === saved.name &&
    next.isRequired === saved.isRequired &&
    next.isSecret === saved.isSecret &&
    next.value === saved.value &&
    next.valueFromRequestHeader === saved.valueFromRequestHeader
  );
}

export function customHeaderFields(
  draft: CustomHeaderDraft,
): CustomHeaderFields {
  const base = {
    name: draft.name.trim(),
    description: draft.description,
    isRequired: draft.isRequired,
  };
  if (draft.source === "forwarded") {
    return {
      ...base,
      isSecret: false,
      valueFromRequestHeader: draft.fromHeader.trim(),
    };
  }
  // Leaving the value out keeps a saved secret's stored one.
  return {
    ...base,
    isSecret: draft.isSecret,
    value: draft.value || undefined,
  };
}

/**
 * The names of the credentials that set this header themselves, so their value
 * is sent instead of the server's. One that is off is never used. The API
 * calls a credential created from the server's own headers "backfill": its
 * header copies are not sent, but a token it signs in for still is.
 */
export function credentialsSettingHeader(
  name: string,
  credentials: readonly AuthClient[],
): string[] {
  const key = headerKey(name);
  if (!key) return [];
  return credentials
    .filter(
      (credential) =>
        credential.enabled &&
        ((key === "authorization" &&
          generatesAuthorization(credential.clientType)) ||
          (credential.authClientSource !== "backfill" &&
            credential.headers.some(
              (header) => headerKey(header.name) === key,
            ))),
    )
    .map((credential) => credential.name);
}

/** The characters HTTP allows in a header name. */
const HEADER_NAME = /^[!#$%&'*+.^_`|~0-9A-Za-z-]+$/;

/**
 * Why the headers cannot be saved yet, or null when they can. Only rows that
 * would be written are checked: a saved header the server already accepts
 * never blocks a change to another one.
 */
export function customHeadersProblem(
  drafts: readonly CustomHeaderDraft[],
  saved: readonly RemoteMcpServerHeader[] = [],
): string | null {
  const savedById = new Map(saved.map((header) => [header.id, header]));
  for (const draft of drafts) {
    const existing = draft.id ? savedById.get(draft.id) : undefined;
    if (existing && matchesSaved(draft, existing)) continue;
    const name = draft.name.trim();
    if (!name) return "Every header needs a name.";
    if (!HEADER_NAME.test(name)) return invalidNameProblem(name);
    // The server keeps an unchanged name beside an older one it collides with.
    const key = headerKey(name);
    if (
      existing?.name !== name &&
      drafts.some((other) => other !== draft && headerKey(other.name) === key)
    ) {
      return `“${name}” is listed twice.`;
    }
    const reserved = reservedNameProblem(name);
    if (reserved) return reserved;
    if (draft.source === "forwarded") {
      const problem = callerHeaderProblem(name, draft.fromHeader);
      if (problem) return problem;
      const from = draft.fromHeader.trim();
      if (!HEADER_NAME.test(from)) return invalidNameProblem(from);
      continue;
    }
    if (!draft.value.trim() && !keepsStoredSecret(draft)) {
      return draft.hasStoredSecret && !draft.isSecret
        ? `Enter the value for “${name}” again to store it as plain text. The saved secret can't be shown.`
        : `Enter a value for “${name}”.`;
    }
  }
  if (!renameOrder(drafts, saved)) {
    return "These headers trade names with each other. Save one under a new name first.";
  }
  return null;
}

function invalidNameProblem(name: string): string {
  return `“${name}” can't be a header name. Leave out spaces and separators such as “:”.`;
}

/**
 * The saved drafts, ordered so each takes a name only once the header that
 * held it has given it up: the server refuses a name still in use. Null when
 * no order works, because headers trade names.
 */
export function renameOrder(
  drafts: readonly CustomHeaderDraft[],
  saved: readonly RemoteMcpServerHeader[],
): CustomHeaderDraft[] | null {
  const held = new Map(saved.map((header) => [header.id, header.name]));
  const kept = new Set(drafts.map((draft) => draft.id));
  for (const id of held.keys()) if (!kept.has(id)) held.delete(id);
  const ordered: CustomHeaderDraft[] = [];
  let waiting = drafts.filter((draft) => draft.id && held.has(draft.id));
  while (waiting.length > 0) {
    const blocked: CustomHeaderDraft[] = [];
    for (const draft of waiting) {
      const id = draft.id ?? "";
      const name = draft.name.trim();
      const taken =
        name !== held.get(id) &&
        [...held].some(
          ([other, otherName]) =>
            other !== id && headerKey(otherName) === headerKey(name),
        );
      if (taken) {
        blocked.push(draft);
        continue;
      }
      held.set(id, name);
      ordered.push(draft);
    }
    if (blocked.length === waiting.length) return null;
    waiting = blocked;
  }
  return ordered;
}
