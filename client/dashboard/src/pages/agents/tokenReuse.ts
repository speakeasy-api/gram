import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import {
  type CatalogEntry,
  catalogEntryForIssuer,
} from "./credentials/workloadCatalog";

/** The catalog key of Claude Tag, whose tokens are never sent twice. */
export const CLAUDE_TAG_KEY = "claude-tag";

/**
 * Whether Speakeasy runs this issuer for its own assistant sandboxes. Those
 * sandboxes sign in with the same token more than once, so reuse must stay
 * on. This reads the name and tag the server gives the issuer, not the reuse
 * flag itself, which is the very setting being protected.
 */
export function isManagedRuntimeIssuer(issuer: WorkloadIssuer): boolean {
  return (
    /^kit-runtime-[0-9a-f]{32}$/.test(issuer.name) &&
    issuer.tags.length === 1 &&
    issuer.tags[0] === "kit-runtime"
  );
}

/**
 * What an operator may do with an issuer's token reuse setting:
 * - `full`: turn it on or off;
 * - `clear-only`: only turn it off, for a platform that never needs reuse but
 *   was opted in anyway;
 * - `none`: nothing, either because the platform never needs reuse and it is
 *   off, or because Speakeasy's own runtime depends on it.
 */
export type TokenReuseControl = "full" | "clear-only" | "none";

export function tokenReuseControl(
  issuer: WorkloadIssuer,
  catalog: { entries: CatalogEntry[]; isPending: boolean; isError: boolean },
): TokenReuseControl {
  if (isManagedRuntimeIssuer(issuer)) return "none";
  // Until the catalog answers, any issuer might be Claude Tag's, so reuse is
  // never offered: an existing opt-in can still be turned off.
  const unknown = catalog.isPending || catalog.isError;
  if (
    unknown ||
    catalogEntryForIssuer(catalog.entries, issuer.issuer)?.key ===
      CLAUDE_TAG_KEY
  ) {
    return issuer.allowAssertionReuse ? "clear-only" : "none";
  }
  return "full";
}
