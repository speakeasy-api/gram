import { useProject } from "@/contexts/Auth";
import { useEffectiveUserSessionIssuers } from "@/hooks/useEffectiveUserSessionIssuers";
import { useLocalStorageState } from "@/hooks/useLocalStorageState";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";

/** The tabs a provider's page shows, in order, by URL segment. */
export const PROVIDER_TABS = [
  "connections",
  "mcp-servers",
  "settings",
] as const;
export type ProviderTab = (typeof PROVIDER_TABS)[number];

/** With connection health: Overview first, and Connection Logs beside Connections. */
export const HEALTH_PROVIDER_SEGMENTS = [
  "overview",
  "connections",
  "connection-logs",
  "mcp-servers",
  "settings",
] as const;
export type HealthProviderSegment = (typeof HEALTH_PROVIDER_SEGMENTS)[number];

/** The slug the organization's own provider is created with. */
const DEFAULT_PROVIDER_SLUG = "default";

/**
 * The MCP sign-ins this project's servers can use: the
 * organization-wide ones first, then the project's own, each by name. Read
 * through the project, so anyone who can see its sessions can pick one.
 */
export function useProjectProviders(): {
  providers: UserSessionIssuer[];
  isLoading: boolean;
  isError: boolean;
} {
  const project = useProject();
  const { issuers, isLoading, isError } = useEffectiveUserSessionIssuers({
    projectSlug: project.slug,
  });
  return { providers: issuers, isLoading, isError };
}

/** The provider this project's MCP Sign-in opened on last, by id. */
export function useLastProvider(): readonly [
  string | null,
  (issuerId: string) => void,
] {
  const project = useProject();
  return useLocalStorageState<string | null>(
    `mcp-sessions:last-provider:${project.id}`,
    null,
  );
}

/**
 * Which provider MCP Sign-in opens on: the one asked for, else the one
 * picked last, else the organization's default, else the first listed.
 */
export function initialProvider(
  providers: UserSessionIssuer[],
  { requested, last }: { requested?: string | null; last?: string | null },
): UserSessionIssuer | undefined {
  const byId = (id: string | null | undefined) =>
    id ? providers.find((provider) => provider.id === id) : undefined;
  return (
    byId(requested) ??
    byId(last) ??
    providers.find(
      (provider) =>
        provider.projectId === "" && provider.slug === DEFAULT_PROVIDER_SLUG,
    ) ??
    providers[0]
  );
}

/** Where the provider's scope reads, beside its name. */
export function providerScopeLabel(
  provider: Pick<UserSessionIssuer, "projectId">,
): string {
  return provider.projectId === "" ? "Organization-wide" : "This project";
}

/** The self-registration (DCR) mode as Settings words it. */
export function selfRegistrationLabel(mode: string): string {
  return mode === "disabled" ? "Off" : "On";
}

/**
 * Which new clients can get in on their own, from both self-service paths:
 * a client ID metadata document (CIMD) and self-registration (DCR). With both
 * off, a client gets in only when an admin registers it.
 */
export function effectiveClientAccessLabel(
  provider: Pick<
    UserSessionIssuer,
    "clientIdMetadataAdmissionMode" | "dynamicClientRegistrationAdmissionMode"
  >,
): string {
  const selfRegistration =
    provider.dynamicClientRegistrationAdmissionMode !== "disabled";
  switch (provider.clientIdMetadataAdmissionMode) {
    case "open":
    // "reporting" is a legacy value that admits what "open" admits.
    case "reporting":
      return selfRegistration ? "Any client" : "Clients with a document";
    case "presets":
      return selfRegistration
        ? "Known or self-registered clients"
        : "Known clients only";
    case "disabled":
    default:
      return selfRegistration
        ? "Self-registered clients only"
        : "Admin-registered clients only";
  }
}
