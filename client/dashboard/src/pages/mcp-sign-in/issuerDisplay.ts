import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import type { UserSessionIssuerFieldMismatch } from "@gram/client/models/components/usersessionissuerfieldmismatch.js";
import type { UserSessionIssuerMigrationClient } from "@gram/client/models/components/usersessionissuermigrationclient.js";
import type { UserSessionIssuerMigrationServerImpact } from "@gram/client/models/components/usersessionissuermigrationserverimpact.js";

/**
 * How the authorization server's MCP servers sign clients in. A shared one
 * this deployment does not serve falls back to one per MCP server, so it says
 * so rather than claiming to be shared.
 */
export function authorizationServerModeLabel(
  issuer: Pick<UserSessionIssuer, "authorizationServerMode" | "issuerUrl">,
): string {
  if (issuer.authorizationServerMode !== "shared") return "One per MCP server";
  return issuer.issuerUrl ? "Shared" : "Shared, unavailable";
}

/** Why a shared authorization server is not served, in plain words. */
export function unavailableReason(
  issuer: Pick<UserSessionIssuer, "authorizationServerUnavailableReason">,
): string {
  const reason = issuer.authorizationServerUnavailableReason;
  if (reason === "pinned_issuer_url_invalid") {
    return "Its fixed issuer URL doesn't belong to it";
  }
  if (reason === "host_not_served") {
    return "This deployment doesn't serve its address";
  }
  return "It isn't available right now";
}

/**
 * The authorization servers another one can be consolidated into: any other
 * organization-wide one, or, for a project's own, one in the same project.
 * The server's preflight still has the final say.
 */
export function consolidationTargets(
  source: UserSessionIssuer,
  pool: UserSessionIssuer[],
): UserSessionIssuer[] {
  return pool.filter(
    (candidate) =>
      candidate.id !== source.id &&
      (candidate.projectId === "" ||
        (source.projectId !== "" && candidate.projectId === source.projectId)),
  );
}

const sessionDuration = (hours: string): string => {
  const value = Number(hours);
  if (!Number.isFinite(value)) return hours;
  if (value % 24 === 0) {
    const days = value / 24;
    return `${days} ${days === 1 ? "day" : "days"}`;
  }
  return `${value} ${value === 1 ? "hour" : "hours"}`;
};

const inactivityTimeout = (seconds: string): string => {
  if (seconds === "") return "None";
  const value = Number(seconds);
  if (!Number.isFinite(value)) return seconds;
  if (value % 3600 === 0) return sessionDuration(String(value / 3600));
  const minutes = Math.round(value / 60);
  return `${minutes} ${minutes === 1 ? "minute" : "minutes"}`;
};

const configured = (value: string): string =>
  value === "" ? "None" : "Configured";

/**
 * What each setting a consolidation preflight compares is called, and how its
 * values read. Fields the server adds later fall back to their raw name and
 * values rather than disappearing from the warning.
 */
const MISMATCH_FIELDS: Record<
  string,
  { label: string; value: (raw: string) => string }
> = {
  session_duration_hours: { label: "Session length", value: sessionDuration },
  session_inactivity_timeout_seconds: {
    label: "Inactivity timeout",
    value: inactivityTimeout,
  },
  client_id_metadata_admission_mode: {
    label: "Client admission",
    value: (raw) =>
      ({
        disabled: "No self-describing clients",
        presets: "Approved clients only",
        open: "Any client",
        reporting: "Any client",
      })[raw] ?? raw,
  },
  allowed_redirect_hosts: {
    label: "Allowed redirect hosts",
    value: (raw) => raw || "Any host",
  },
  dynamic_client_registration_admission_mode: {
    label: "Self-registration",
    value: (raw) => ({ enabled: "On", disabled: "Off" })[raw] ?? raw,
  },
  authn_challenge_mode: {
    label: "Sign-in flow",
    value: (raw) =>
      ({ chain: "Chained", interactive: "Interactive" })[raw] ?? raw,
  },
  trusted_remote_session_issuer_id: {
    label: "Trusted identity provider",
    value: configured,
  },
  trusted_remote_session_client_id: {
    label: "Trusted identity provider client",
    value: configured,
  },
  authorization_server_mode: {
    label: "Mode",
    value: (raw) =>
      raw === "shared"
        ? "Shared"
        : raw === "endpoint"
          ? "One per MCP server"
          : raw,
  },
  use_authentication_host: {
    label: "Authentication host",
    value: (raw) => (raw === "true" ? "Used" : "Not used"),
  },
  issuer_url: {
    label: "Issuer URL",
    value: (raw) => (raw === "" ? "None, one per MCP server" : raw),
  },
};

/** Settings worded only by whether they are configured, by what they name. */
const CONFIGURED_ONLY_FIELDS: Record<string, string> = {
  trusted_remote_session_issuer_id: "provider",
  trusted_remote_session_client_id: "client",
};

/** How one of an authorization server's settings reads on the page. */
export function settingValue(field: string, raw: string): string {
  return MISMATCH_FIELDS[field]?.value(raw) ?? raw;
}

/** One consolidation warning, in the words the page uses. */
export function describeMismatch(mismatch: UserSessionIssuerFieldMismatch): {
  label: string;
  from: string;
  to: string;
} {
  const field = MISMATCH_FIELDS[mismatch.field];
  if (!field) {
    return {
      label: mismatch.field,
      from: mismatch.sourceValue || "None",
      to: mismatch.targetValue || "None",
    };
  }
  let from = field.value(mismatch.sourceValue);
  let to = field.value(mismatch.targetValue);
  // Two different identity providers, or clients, read the same once reduced
  // to whether one is configured; say they differ instead.
  const noun = CONFIGURED_ONLY_FIELDS[mismatch.field];
  if (from === to && noun) {
    from = `One ${noun}`;
    to = "A different one";
  }
  return { label: field.label, from, to };
}

/** Whether consolidating moves clients to a different issuer URL. */
export function changesIssuerUrl(
  warnings: UserSessionIssuerFieldMismatch[],
): boolean {
  return warnings.some((warning) => warning.field === "issuer_url");
}

/**
 * The provider an OAuth client signs people in with, as its host: an issuer
 * URL reads as a site the user recognizes. Falls back to the raw value, or
 * "an unknown provider" when there is none.
 */
export function providerLabel(
  client: Pick<UserSessionIssuerMigrationClient, "providerIssuer">,
): string {
  if (!client.providerIssuer) return "an unknown provider";
  try {
    return new URL(client.providerIssuer).host;
  } catch {
    return client.providerIssuer;
  }
}

/** The distinct providers of some OAuth clients, joined for a sentence. */
export function providersLabel(
  clients: Pick<UserSessionIssuerMigrationClient, "providerIssuer">[],
): string {
  const labels = [...new Set(clients.map(providerLabel))];
  if (labels.length <= 1) return labels[0] ?? "no provider";
  return `${labels.slice(0, -1).join(", ")} and ${labels.at(-1)}`;
}

/** An MCP server in a consolidation preview, by name, then slug. */
export function impactServerName(
  impact: Pick<
    UserSessionIssuerMigrationServerImpact,
    "mcpServerName" | "mcpServerSlug"
  >,
): string {
  return impact.mcpServerName || impact.mcpServerSlug || "Unnamed MCP server";
}

/**
 * What consolidating does to one MCP server's OAuth clients, in one sentence.
 * The most serious reason decides it: a blocker over a change, a change over
 * a pinned client.
 */
export function describeServerImpact(
  impact: UserSessionIssuerMigrationServerImpact,
): string {
  const before = providersLabel(impact.clientsBefore);
  const after = providersLabel(impact.clientsAfter);
  const reasons = new Set<string>(impact.reasons);
  if (reasons.has("provider_not_in_metadata")) {
    // The offending clients are the ones it gains; it already used the rest.
    const before = new Set(
      impact.clientsBefore.map((client) => client.remoteSessionClientId),
    );
    const gained = impact.clientsAfter.filter(
      (client) => !before.has(client.remoteSessionClientId),
    );
    return `Would use an OAuth client for ${providersLabel(gained.length > 0 ? gained : impact.clientsAfter)}, which the resource behind it doesn't accept.`;
  }
  if (reasons.has("multiple_clients_for_provider")) {
    // Name only the providers that would have several clients.
    const counts = new Map<string, number>();
    for (const client of impact.clientsAfter) {
      const label = providerLabel(client);
      counts.set(label, (counts.get(label) ?? 0) + 1);
    }
    const duplicated = impact.clientsAfter.filter(
      (client) => (counts.get(providerLabel(client)) ?? 0) > 1,
    );
    const named = duplicated.length > 0 ? providersLabel(duplicated) : after;
    return `Would use more than one OAuth client for ${named}.`;
  }
  if (reasons.has("gains_client")) {
    return `Would start asking people to connect ${after}.`;
  }
  if (reasons.has("loses_client")) {
    return `Would stop asking people to connect ${before}.`;
  }
  if (reasons.has("changes_provider")) {
    return `Would switch from ${before} to ${after}.`;
  }
  if (reasons.has("changes_clients")) {
    return `Would use a different OAuth client for ${after}.`;
  }
  return "Keeps its current OAuth client.";
}

/** What an admin does to clear a server's blocker before consolidating. */
export function serverImpactRemedy(
  impact: Pick<UserSessionIssuerMigrationServerImpact, "hosted" | "reasons">,
): string {
  // A hosted server uses every OAuth client its authorization server lists,
  // so only removing one from that list changes what it uses.
  if (impact.hosted) {
    return "Remove the extra OAuth client from one of these MCP sign-ins, then try again.";
  }
  if (impact.reasons.includes("multiple_clients_for_provider")) {
    return "Keep one OAuth client for that provider in its authentication settings, then try again.";
  }
  return "Choose an OAuth client the resource behind it accepts in its authentication settings, then try again.";
}
