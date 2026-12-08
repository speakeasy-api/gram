import type { ApiKeyRevocationScope } from "@/lib/gramAdminApi";

export type ApiKeysView = "idle";

export type ApiKeysSearch = {
  scope?: ApiKeyRevocationScope;
  value?: string;
  // The Idle keys tab; the Revoke tab when unset.
  view?: ApiKeysView;
};

export const SCOPE_IDS: readonly ApiKeyRevocationScope[] = [
  "organization",
  "project",
  "key",
];

function isScope(value: unknown): value is ApiKeyRevocationScope {
  return (
    typeof value === "string" &&
    (SCOPE_IDS as readonly string[]).includes(value)
  );
}

// The scope and target live in the address so the organization and project
// pages can link straight to a filled-in form.
export function apiKeysSearch(search: Record<string, unknown>): ApiKeysSearch {
  return {
    scope: isScope(search.scope) ? search.scope : undefined,
    value:
      typeof search.value === "string" && search.value !== ""
        ? search.value
        : undefined,
    view: search.view === "idle" ? "idle" : undefined,
  };
}
