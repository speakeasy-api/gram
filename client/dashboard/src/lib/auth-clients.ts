import { enumPresentation } from "@/lib/enum";
import type { AuthClient } from "@gram/client/models/components/authclient.js";

/**
 * How Speakeasy reaches an upstream on a caller's behalf, in the words an
 * administrator uses. The backend calls these auth clients; the dashboard
 * calls them credentials.
 */
const CLIENT_TYPE_LABEL: Record<string, string> = {
  remote_session: "Each person's own account",
  service_account: "Service account",
  static_credential: "Static credential",
  pass_through: "Caller-supplied header",
  ema: "Enterprise-managed sign-in",
  slack_app: "Slack app",
};

const CLIENT_TYPE_HINT: Record<string, string> = {
  remote_session:
    "Everyone connects their own account. Nobody can use another person's connection.",
  service_account:
    "Everyone who may use it acts as the same account. The service records their actions as that account.",
  static_credential:
    "Everyone who may use it sends the same stored secret. The service records their actions as that identity.",
  pass_through:
    "The calling app sends its own header, and Speakeasy forwards it to the resource behind this server.",
  ema: "Your identity provider vouches for the person, so nobody signs in to the resource behind this server.",
  slack_app:
    "Stores encrypted Slack app credentials for an assistant's built-in Slack tools and webhooks.",
};

/** Single place deciding which RBAC scope is required to create or update Slack app auth clients. */
export const SLACK_APP_AUTH_CLIENT_SCOPE = "org:admin" as const;

/** Stable policy resource ID for the built-in assistant-slack platform toolset (PlatformToolsetID("assistant-slack")). */
export const ASSISTANT_SLACK_TOOLSET_ID =
  "8142a254-e580-54b7-9dae-7151efe642bf" as const;

export function clientTypeLabel(clientType: string): string {
  return enumPresentation(CLIENT_TYPE_LABEL, clientType, "Credential");
}

export function clientTypeHint(clientType: string): string {
  return enumPresentation(CLIENT_TYPE_HINT, clientType, "");
}

/** The client types a role can be allowed or blocked from, in display order. */
export const CLIENT_TYPES = [
  "remote_session",
  "service_account",
  "static_credential",
  "pass_through",
  "ema",
  "slack_app",
] as const;

type StatusPresentation = {
  label: string;
  hint: string;
  tone: "success" | "warning" | "destructive" | "neutral";
};

const NO_AUTH_STATUS: StatusPresentation = {
  label: "No authentication",
  hint: "Speakeasy sends no credentials to the resource behind this server. Callers still need access to the server itself.",
  tone: "neutral",
};

/**
 * The upstream asks for sign-in, but the server has no credential turned on to
 * send it.
 */
export const SIGN_IN_DETECTED_STATUS: StatusPresentation = {
  label: "Setup incomplete",
  hint: "The resource behind this server needs credentials, but none is set up and turned on. Add or turn on a credential below.",
  tone: "destructive",
};

/** A status this dashboard does not know, never read as needing none. */
export const UNKNOWN_STATUS: StatusPresentation = {
  label: "Status unavailable",
  hint: "Refresh the page to load the sign-in status of the resource behind this server.",
  tone: "warning",
};

export const UPSTREAM_AUTH_STATUS: Record<string, StatusPresentation> = {
  configured: {
    label: "Credentials set up",
    hint: "Callers reach the resource behind this server with one of the credentials below.",
    tone: "success",
  },
  setup_incomplete: {
    label: "Setup incomplete",
    hint: "This server signs in to the resource behind it in a way no credential below records yet. Add a credential for it.",
    tone: "destructive",
  },
  no_auth_required: NO_AUTH_STATUS,
};

/** The other servers a change to this client also changes. */
export function otherServers(
  client: AuthClient,
  mcpServerId: string,
): AuthClient["servers"] {
  return client.servers.filter((server) => server.id !== mcpServerId);
}

export function serverLabel(server: {
  name?: string | undefined;
  slug?: string | undefined;
}): string {
  return server.name?.trim() || server.slug?.trim() || "Unnamed server";
}
