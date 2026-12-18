import {
  accountCatalogProvider,
  pendingAccountProvider,
} from "@/pages/catalog/account-provider";
import type { CatalogServer } from "@/pages/catalog/hooks";
import type { McpServer } from "@gram/client/models/components/mcpserver";
import { oktaSelectionForUrl } from "@/pages/catalog/provider-setup/okta";
import { bambooHRSelectionForUrl } from "@/pages/catalog/provider-setup/bamboohr";
import { netSuiteSelectionForUrl } from "@/pages/catalog/provider-setup/netsuite";
import { pendoSelectionForUrl } from "@/pages/catalog/provider-setup/pendo";
import { pigmentSelectionForUrl } from "@/pages/catalog/provider-setup/pigment";
import { snowflakeSelectionForUrl } from "@/pages/catalog/provider-setup/snowflake";
import {
  salesforceSelectionForUrl,
  salesforceConnection,
} from "@/pages/catalog/provider-setup/salesforce";
import {
  initialState,
  steps,
  type State,
  type Provider,
} from "@/pages/catalog/provider-setup/state";
import type { ServerInstallStatus } from "@/pages/catalog/useRemoteMcpInstallWorkflow";

export type SetupProvider = Provider;

/**
 * The Speakeasy catalogue entries each guided setup serves. A new guided
 * setup registers its entry names here, so its installs keep opening it when
 * a new catalogue version changes their URL. Okta and Snowflake install from
 * account templates rather than code catalogue entries and match by URL.
 */
const setupProviderEntries: Partial<Record<SetupProvider, readonly string[]>> =
  {
    slack: ["com.slack/mcp"],
    github: ["com.github/mcp"],
    salesforce: ["com.salesforce/hosted-mcp"],
    clay: ["com.clay/mcp"],
    greenhouse: ["com.greenhouse/mcp"],
    lattice: ["com.latticehq/mcp"],
    bamboohr: ["com.bamboohr/mcp"],
    netsuite: ["com.netsuite/mcp"],
    airtable: ["com.airtable/mcp"],
    hackerrank: ["com.hackerrank/mcp"],
    "gc-ai": ["ai.gc/mcp"],
    omni: ["co.omni/mcp"],
    thoughtspot: ["com.thoughtspot/mcp"],
    pendo: ["io.pendo/mcp"],
    pigment: ["com.pigment/mcp"],
    bigquery: ["com.googleapis.bigquery/mcp"],
    "compute-engine": ["com.googleapis.compute/mcp"],
  };

/** The guided setup that serves a catalogue entry, if any. */
export function setupProviderForEntry(
  entry: string | undefined,
): SetupProvider | null {
  if (!entry) return null;
  for (const [provider, entries] of Object.entries(setupProviderEntries)) {
    if (entries?.includes(entry)) return provider as SetupProvider;
  }
  return null;
}

/**
 * An installed server's upstream, as far as guided setup cares.
 * catalogueEntry is the entry the server recorded at install, which the
 * server only records when the installed URL is one of that entry's
 * versions. A catalog listing's registry name is not one: it is only a name.
 */
export type SetupRemote = { url?: string; catalogueEntry?: string };

/**
 * The guided setup for an installed server: by the catalogue entry it was
 * installed from, or by its URL when it records no entry (installs made
 * before version tracking, and servers added by URL).
 */
export function setupProviderFor(
  remote: SetupRemote | undefined,
): SetupProvider | null {
  return (
    setupProviderForEntry(remote?.catalogueEntry) ??
    setupProviderForUrl(remote?.url)
  );
}

/** Match exact official upstream endpoints, never names or hostname substrings. */
export function setupProviderForUrl(
  value: string | undefined,
): SetupProvider | null {
  if (!value) return null;
  const pending = pendingAccountProvider(value);
  if (pending) return pending;
  if (bambooHRSelectionForUrl(value)) return "bamboohr";
  if (netSuiteSelectionForUrl(value)) return "netsuite";
  if (pigmentSelectionForUrl(value)) return "pigment";
  try {
    const url = new URL(value);
    if (
      url.protocol !== "https:" ||
      url.port ||
      url.search ||
      url.hash ||
      url.username ||
      url.password
    )
      return null;
    const path = url.pathname.replace(/\/+$/, "");
    if (url.origin === "https://mcp.slack.com" && path === "/mcp")
      return "slack";
    if (url.origin === "https://api.githubcopilot.com" && path === "/mcp")
      return "github";
    if (url.origin === "https://mcp.airtable.com" && path === "/mcp")
      return "airtable";
    if (pendoSelectionForUrl(value)) return "pendo";
    if (
      url.origin === "https://bigquery.googleapis.com" &&
      url.pathname === "/mcp"
    )
      return "bigquery";
    if (
      url.origin === "https://compute.googleapis.com" &&
      url.pathname === "/mcp"
    )
      return "compute-engine";
    if (url.origin === "https://www.hackerrank.com" && path === "/work/mcp")
      return "hackerrank";
    if (url.origin === "https://agent.thoughtspot.app" && path === "/mcp")
      return "thoughtspot";
    if (url.origin === "https://app.gc.ai" && url.pathname === "/api/mcp")
      return "gc-ai";
    if (
      url.origin === "https://callbacks.omniapp.co" &&
      path === "/callback/mcp"
    )
      return "omni";
    if (url.origin === "https://api.clay.com" && url.pathname === "/v3/mcp")
      return "clay";
    if (url.origin === "https://mcp.greenhouse.io" && url.pathname === "/mcp")
      return "greenhouse";
    if (url.origin === "https://api.latticehq.com" && url.pathname === "/mcp")
      return "lattice";
    if (salesforceSelectionForUrl(value)) return "salesforce";
    if (snowflakeSelectionForUrl(value)) return "snowflake";
    if (oktaSelectionForUrl(value)) return "okta";
    return null;
  } catch {
    return null;
  }
}
export type GuidedSetupStatus = "unavailable" | "pending" | "done";
/**
 * The team-wide guided setup state of an installed server: no guided setup,
 * not yet marked done, or marked done. Per-tab step progress is local to the
 * Setup page and deliberately not part of this.
 */
export function guidedSetupStatus(
  mcpServer:
    | Pick<McpServer, "remoteMcpServerId" | "setupGuideCompletedAt">
    | undefined,
  remote: SetupRemote | undefined,
): GuidedSetupStatus {
  if (!mcpServer?.remoteMcpServerId || !setupProviderFor(remote))
    return "unavailable";
  return mcpServer.setupGuideCompletedAt ? "done" : "pending";
}
/** Catalog entries whose installed server opens a guided Setup page. */
export function catalogServerHasGuidedSetup(server: CatalogServer): boolean {
  return (
    !!accountCatalogProvider(server) ||
    !!server.remotes?.some(
      (remote) =>
        remote.transportType === "streamable-http" &&
        !!setupProviderForUrl(remote.url),
    )
  );
}
export function providerSetupInstallTarget(
  servers: { remotes?: { url: string }[] | undefined }[],
  statuses: ServerInstallStatus[],
): string | null {
  if (
    servers.length !== 1 ||
    statuses.length !== 1 ||
    !setupProviderForUrl(statuses[0]?.remoteUrl)
  )
    return null;
  const result = statuses[0];
  if (result?.identityMode !== "user") return null;
  if (
    !result?.mcpServerId ||
    !result.mcpServerParam ||
    (result.status !== "completed" && !result.setupRequired)
  )
    return null;
  return result.mcpServerParam;
}
export function providerProgressKey(
  provider: SetupProvider,
  userId: string,
  orgId: string,
  projectId: string,
  serverId: string,
): string {
  return `provider-setup:${provider}:v1:${[userId, orgId, projectId, serverId].map(encodeURIComponent).join(":")}`;
}
/** Forget this tab's saved Setup progress for a server, for every provider. */
export function clearProviderProgress(serverId: string): void {
  const suffix = `:${encodeURIComponent(serverId)}`;
  try {
    for (let i = sessionStorage.length - 1; i >= 0; i--) {
      const key = sessionStorage.key(i);
      if (key?.startsWith("provider-setup:") && key.endsWith(suffix))
        sessionStorage.removeItem(key);
    }
  } catch {
    // Storage can be unavailable; Setup then has nothing saved to restore.
  }
}
export function saveProviderProgress(key: string, state: State): void {
  try {
    sessionStorage.setItem(
      key,
      JSON.stringify({
        revision: state.provider === "salesforce" ? 5 : 2,
        step: state.step,
        done: state.done.filter(
          (step) => !["credentials", "test"].includes(step),
        ),
        values: {
          ...(state.provider === "github" ? { org: state.values.org } : {}),
          ...(state.provider === "salesforce"
            ? {
                environment: state.values.environment,
                salesforceServer: state.values.salesforceServer,
                salesforceDomain: state.values.salesforceDomain,
                configurationPending: state.configChanged,
                sourceFingerprint: state.sourceFingerprint,
              }
            : {}),
          ...(state.provider === "bamboohr"
            ? {
                bambooHRSubdomain: state.values.bambooHRSubdomain,
                bambooHREntityScopes: state.values.bambooHREntityScopes,
                configurationPending: state.configChanged,
                sourceFingerprint: state.sourceFingerprint,
              }
            : {}),
          ...(state.provider === "netsuite"
            ? {
                netSuiteAccountId: state.values.netSuiteAccountId,
                configurationPending: state.configChanged,
                sourceFingerprint: state.sourceFingerprint,
              }
            : {}),
          ...(state.provider === "pendo"
            ? {
                pendoRegion: state.values.pendoRegion,
                configurationPending: state.configChanged,
                sourceFingerprint: state.sourceFingerprint,
              }
            : {}),
          ...(state.provider === "pigment"
            ? {
                pigmentWorkspaceUrl: state.values.pigmentWorkspaceUrl,
                pigmentCallbackUrl: state.values.pigmentCallbackUrl,
                pigmentCallbackAllowed: state.values.pigmentCallbackAllowed,
                configurationPending: state.configChanged,
                sourceFingerprint: state.sourceFingerprint,
              }
            : {}),
          ...(state.provider === "okta"
            ? {
                oktaOrg: state.values.oktaOrg,
                oktaAppType: state.values.oktaAppType,
                configurationPending: state.configChanged,
                sourceFingerprint: state.sourceFingerprint,
              }
            : {}),
          ...(state.provider === "snowflake"
            ? {
                host: state.values.host,
                network: state.values.network,
                method: state.values.method,
                database: state.values.database,
                schema: state.values.schema,
                serverName: state.values.serverName,
                agent: state.values.agent,
                toolName: state.values.toolName,
                toolTitle: state.values.toolTitle,
                toolDescription: state.values.toolDescription,
                creatorRole: state.values.creatorRole,
                accessRole: state.values.accessRole,
                warehouse: state.values.warehouse,
                users: state.values.users,
                oauthIntegration: state.values.oauthIntegration,
                configurationPending: state.configChanged,
                sourceFingerprint: state.sourceFingerprint,
              }
            : {}),
          ...(state.provider !== "salesforce"
            ? { appChoice: state.values.appChoice }
            : {}),
          ...(state.accessChosen ? { access: state.values.access } : {}),
        },
      }),
    );
  } catch {
    /* Storage may be disabled. The flow still works in memory. */
  }
}
export function loadProviderProgress(
  provider: SetupProvider,
  key: string,
  defaults?: Partial<State["values"]>,
  sourceFingerprint?: string,
): State {
  const initial = initialState(provider);
  Object.assign(initial.values, defaults);
  if (
    ["snowflake", "okta", "bamboohr", "netsuite", "pendo", "pigment"].includes(
      provider,
    )
  )
    initial.sourceFingerprint = sourceFingerprint;
  if (provider === "salesforce") {
    initial.sourceFingerprint = sourceFingerprint;
    Object.assign(initial.values, {
      integration: "native",
      instanceUrl: "",
      appChoice: "new",
    });
  }
  try {
    const value: unknown = JSON.parse(sessionStorage.getItem(key) ?? "null");
    if (
      !value ||
      typeof value !== "object" ||
      !("revision" in value) ||
      (provider === "salesforce"
        ? value.revision !== 4 && value.revision !== 5
        : value.revision !== 1 && value.revision !== 2)
    )
      return initial;
    if (
      !("values" in value) ||
      !value.values ||
      typeof value.values !== "object"
    )
      return initial;
    const { values } = value;
    const legacySalesforceRevision =
      provider === "salesforce" && value.revision === 4;
    const changedSource =
      (provider === "salesforce" ||
        provider === "snowflake" ||
        provider === "okta" ||
        provider === "bamboohr" ||
        provider === "netsuite" ||
        provider === "pendo" ||
        provider === "pigment") &&
      !!defaults &&
      !!sourceFingerprint &&
      (!("sourceFingerprint" in values) ||
        values.sourceFingerprint !== sourceFingerprint);
    if (
      provider === "github" &&
      "org" in values &&
      typeof values.org === "string" &&
      values.org.length <= 10000
    )
      initial.values.org = values.org;
    if (
      provider !== "salesforce" &&
      "appChoice" in values &&
      (values.appChoice === "new" || values.appChoice === "existing")
    )
      initial.values.appChoice = values.appChoice;
    if (
      "access" in values &&
      (values.access === "all" || values.access === "read") &&
      // Legacy snapshots always wrote the default; retain only the narrower choice.
      (value.revision === 2 || values.access === "read")
    ) {
      initial.values.access = values.access;
      initial.accessChosen = true;
    }
    if (provider === "salesforce") {
      initial.configChanged =
        "configurationPending" in values &&
        values.configurationPending === true;
      for (const field of [
        "environment",
        "salesforceServer",
        "salesforceDomain",
      ] as const) {
        const candidate = (values as Record<string, unknown>)[field];
        if (
          (!defaults ||
            !sourceFingerprint ||
            (initial.configChanged && !changedSource)) &&
          typeof candidate === "string" &&
          candidate.length <= 2048
        )
          initial.values[field] = candidate;
      }
      initial.values.appChoice = "new";
      if (!salesforceConnection({ ...initial.values, salesforceDomain: "" })) {
        initial.values.environment = defaults?.environment ?? "production";
        initial.values.salesforceServer =
          defaults?.salesforceServer ?? "sobject-reads";
      }
      if (!salesforceConnection(initial.values))
        initial.values.salesforceDomain = "";
    }
    if (provider === "netsuite") {
      initial.configChanged =
        !changedSource &&
        "configurationPending" in values &&
        values.configurationPending === true;
      const savedAccountId = (values as Record<string, unknown>)
        .netSuiteAccountId;
      if (
        !changedSource &&
        (!defaults || !sourceFingerprint || initial.configChanged) &&
        typeof savedAccountId === "string" &&
        savedAccountId.length <= 2048
      )
        initial.values.netSuiteAccountId = savedAccountId;
    }
    if (provider === "pendo") {
      initial.configChanged =
        !changedSource &&
        "configurationPending" in values &&
        values.configurationPending === true;
      const savedRegion = (values as Record<string, unknown>).pendoRegion;
      if (
        !changedSource &&
        (!defaults || !sourceFingerprint || initial.configChanged) &&
        typeof savedRegion === "string" &&
        ["us", "us1", "eu", "japan", "australia"].includes(savedRegion)
      )
        initial.values.pendoRegion = savedRegion;
    }
    if (provider === "pigment") {
      initial.configChanged =
        !changedSource &&
        "configurationPending" in values &&
        values.configurationPending === true;
      const savedWorkspace = (values as Record<string, unknown>)
        .pigmentWorkspaceUrl;
      if (
        !changedSource &&
        (!defaults || !sourceFingerprint || initial.configChanged) &&
        typeof savedWorkspace === "string" &&
        savedWorkspace.length <= 2048 &&
        pigmentSelectionForUrl(savedWorkspace)
      )
        initial.values.pigmentWorkspaceUrl = savedWorkspace;
      const savedCallbackUrl = (values as Record<string, unknown>)
        .pigmentCallbackUrl;
      if (
        typeof savedCallbackUrl === "string" &&
        savedCallbackUrl.length <= 2048
      )
        initial.values.pigmentCallbackUrl = savedCallbackUrl;
      const savedCallback = (values as Record<string, unknown>)
        .pigmentCallbackAllowed;
      if (
        !changedSource &&
        savedCallback === "confirmed" &&
        typeof savedCallbackUrl === "string" &&
        savedCallbackUrl !== "" &&
        savedWorkspace === initial.values.pigmentWorkspaceUrl &&
        pigmentSelectionForUrl(initial.values.pigmentWorkspaceUrl)
      )
        initial.values.pigmentCallbackAllowed = "confirmed";
    }
    if (provider === "bamboohr") {
      initial.configChanged =
        !changedSource &&
        "configurationPending" in values &&
        values.configurationPending === true;
      const savedSubdomain = (values as Record<string, unknown>)
        .bambooHRSubdomain;
      if (
        !changedSource &&
        (!defaults || !sourceFingerprint || initial.configChanged) &&
        typeof savedSubdomain === "string" &&
        savedSubdomain.length <= 10000
      )
        initial.values.bambooHRSubdomain = savedSubdomain;
      const savedScopes = (values as Record<string, unknown>)
        .bambooHREntityScopes;
      if (typeof savedScopes === "string" && savedScopes.length <= 10000)
        initial.values.bambooHREntityScopes = savedScopes;
    }
    if (provider === "okta") {
      initial.configChanged =
        "configurationPending" in values &&
        values.configurationPending === true;
      for (const field of ["oktaOrg", "oktaAppType"] as const) {
        const candidate = (values as Record<string, unknown>)[field];
        if (
          !changedSource &&
          (field !== "oktaOrg" ||
            !defaults ||
            !sourceFingerprint ||
            initial.configChanged) &&
          typeof candidate === "string" &&
          candidate.length <= 10000
        )
          initial.values[field] = candidate;
      }
      if (!["web", "native"].includes(initial.values.oktaAppType))
        initial.values.oktaAppType = "web";
    }
    if (provider === "snowflake") {
      initial.configChanged =
        "configurationPending" in values &&
        values.configurationPending === true;
      const fields = [
        "host",
        "network",
        "method",
        "database",
        "schema",
        "serverName",
        "agent",
        "toolName",
        "toolTitle",
        "toolDescription",
        "creatorRole",
        "accessRole",
        "warehouse",
        "users",
        "oauthIntegration",
      ] as const;
      for (const field of fields) {
        const candidate = (values as Record<string, unknown>)[field];
        const sourceField = [
          "host",
          "database",
          "schema",
          "serverName",
        ].includes(field);
        if (
          (!sourceField ||
            !defaults ||
            !sourceFingerprint ||
            (initial.configChanged && !changedSource)) &&
          (!changedSource || sourceField) &&
          typeof candidate === "string" &&
          candidate.length <= 10000
        )
          initial.values[field] = candidate;
      }
      if (!["new", "existing"].includes(initial.values.method))
        initial.values.method = "new";
      if (initial.values.method === "new" && !initial.values.serverName.trim())
        initial.values.serverName = initialState("snowflake").values.serverName;
      if (!["public", "private"].includes(initial.values.network))
        initial.values.network = "public";
    }
    // Resolve branch-specific steps after restoring choices.
    const validSteps = steps(initial).map((step) => step.id);
    if (
      !changedSource &&
      !legacySalesforceRevision &&
      "step" in value &&
      typeof value.step === "string" &&
      validSteps.includes(value.step)
    )
      initial.step = value.step;
    if (changedSource) initial.step = steps(initial)[1]!.id;
    if (provider === "pigment") {
      const prerequisite = !pigmentSelectionForUrl(
        initial.values.pigmentWorkspaceUrl,
      )
        ? "workspace"
        : initial.values.pigmentCallbackAllowed !== "confirmed"
          ? "client"
          : null;
      if (
        prerequisite &&
        (changedSource ||
          validSteps.indexOf(initial.step) > validSteps.indexOf(prerequisite))
      )
        initial.step = prerequisite;
    }
    if (
      !changedSource &&
      !legacySalesforceRevision &&
      "done" in value &&
      Array.isArray(value.done)
    )
      initial.done = value.done.filter(
        (id: unknown): id is string =>
          typeof id === "string" &&
          validSteps.includes(id) &&
          !["credentials", "test"].includes(id) &&
          (provider !== "pigment" ||
            validSteps.indexOf(id) < validSteps.indexOf(initial.step)),
      );
    return initial;
  } catch {
    return initial;
  }
}

export function providerSourceFingerprint(
  remoteMcpServerId: string | undefined,
  source: { url: string; instanceUrl?: string },
): string {
  return JSON.stringify([
    remoteMcpServerId,
    source.url,
    source.instanceUrl ?? "",
  ]);
}
