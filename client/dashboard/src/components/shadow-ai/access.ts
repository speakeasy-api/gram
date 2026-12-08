import type { AIDetection } from "@gram/client/models/components/aidetection.js";
import type { AiScanTarget } from "@gram/client/models/components/aiscantarget.js";
import type { AIToolAccessSummary } from "@gram/client/models/components/aitoolaccesssummary.js";

// The access summary is optional on the wire for one release: the detections
// endpoint predates it, so this dashboard can meet a server that does not
// send it yet, during a deploy or after a rollback. A row without one is a
// tool nobody has decided about and that nothing could enforce a decision
// for, which is exactly what the server would say if it could. Read it
// through here so every consumer agrees on that reading.
export function accessOf(detection: AIDetection): AIToolAccessSummary {
  return (
    detection.access ?? {
      state: "unreviewed",
      decision: "unreviewed",
      enforceable: false,
      rationale: undefined,
    }
  );
}

// Tools that present their verified client ID only when the user's MCP
// configuration names it. Their other sign-ins register a new client, which
// matches no tool, so a block reaches only the configured sign-ins
// (server/internal/aivendors/registry.go).
export const CONFIGURED_CLIENT_ID_TARGETS: ReadonlySet<string> = new Set([
  "cursor",
]);

export const CONFIGURED_CLIENT_ID_TITLE = "Blocks only configured sign-ins";

export function configuredClientIDNote(
  targetId: string,
  displayName: string,
): string {
  // Cursor's document lists a grok.com callback, so a Grok connector can present its ID.
  const alsoGrok =
    targetId === "cursor"
      ? " Grok connectors that present it are blocked too."
      : "";
  return `A block applies to hosted MCP sign-ins that present ${displayName}'s verified client ID.${alsoGrok} ${displayName} presents it only when its MCP configuration sets auth.CLIENT_ID. Sign-ins that register a new client are not blocked. Neither are sign-ins to Platform MCP. Blocked users must ask an organization administrator for access.`;
}

/** A decision is enforced when the tool identifies itself to the MCP gateway,
 *  through a CIMD vendor key or an OAuth client id: the server's rule, kept
 *  here only for the fallback below. */
function isEnforceableTarget(target: AiScanTarget): boolean {
  return (
    target.gatewayClient.cimdVendorKeys.length > 0 ||
    target.gatewayClient.oauthClientIds.length > 0
  );
}

// The scan target's access summary is optional on the wire for one release,
// for the same reason as the detection's: the library endpoint predates it.
// A target without one is read as undecided, and as enforceable by the same
// matcher rule the server applies, so the control is still offered during a
// rollout and the decision lands once the server reports it.
export function scanTargetAccessOf(target: AiScanTarget): AIToolAccessSummary {
  return (
    target.access ?? {
      state: "unreviewed",
      decision: "unreviewed",
      enforceable: isEnforceableTarget(target),
      rationale: undefined,
    }
  );
}

/** Why a decision still applies to a tool the Speakeasy catalog no longer
 *  admits, in the admin's words, or nothing for every other tool. */
export function catalogStatusNote(
  access: AIToolAccessSummary,
): string | undefined {
  const still =
    access.decision === "blocked"
      ? "This block still applies."
      : "This decision still applies.";
  if (access.catalogStatus === "removed") {
    return `Removed from the Speakeasy catalog. ${still}`;
  }
  if (access.catalogStatus === "documents_disabled") {
    return `Sign-in documents are turned off for this client. ${still}`;
  }
  return undefined;
}

/** A built-in listed only so its decision can be cleared: removed from the
 *  catalog, or with nothing for devices to scan for. Devices do not probe for
 *  it, so scan coverage leaves it out. */
export function isDecisionOnly(target: AiScanTarget): boolean {
  if (target.access?.catalogStatus === "removed") return true;
  const { bundleIds, binaries, configDirs, processNames } = target.signatures;
  return (
    target.origin === "default" &&
    target.customized &&
    bundleIds.length +
      binaries.length +
      configDirs.length +
      processNames.length ===
      0
  );
}
