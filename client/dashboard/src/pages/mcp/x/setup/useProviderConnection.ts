import {
  bambooHRConnection,
  bambooHREntityScopes,
  bambooHRScopes,
  bambooHRSelectionForUrl,
} from "@/pages/catalog/provider-setup/bamboohr";
import {
  oktaConnection,
  oktaSelectionForUrl,
} from "@/pages/catalog/provider-setup/okta";
import {
  netSuiteConnection,
  netSuiteSelectionForUrl,
} from "@/pages/catalog/provider-setup/netsuite";
import {
  snowflakeConnection,
  snowflakeSelectionForUrl,
} from "@/pages/catalog/provider-setup/snowflake";
import {
  salesforceConnection,
  salesforceInstance,
  salesforceInstanceConfiguration,
  salesforceInstanceHeader,
  salesforceLogin,
  salesforceScopes,
  SalesforceInstanceConfigurationError,
  salesforceSelectionForUrl,
} from "@/pages/catalog/provider-setup/salesforce";
import {
  BIGQUERY_SCOPE,
  bigQueryOAuth,
} from "@/pages/catalog/provider-setup/bigquery";
import {
  pendoConnection,
  pendoSelectionForUrl,
} from "@/pages/catalog/provider-setup/pendo";
import {
  pigmentConnection,
  pigmentSelectionForUrl,
} from "@/pages/catalog/provider-setup/pigment";
import {
  COMPUTE_ENGINE_SCOPE,
  computeEngineOAuth,
} from "@/pages/catalog/provider-setup/compute-engine";
import { providerSourceFingerprint } from "./provider-setup";
import { invalidateRemoteMcpSourceViews } from "../tabs/settings/sections/sourceInvalidation";
import { invalidateAllRemoteMcpServerHeaders } from "@gram/client/react-query/remoteMcpServerHeaders";
import { useServerClientConfiguration } from "@/lib/authorization-servers/queries/useServerClientConfiguration";
import { invalidateIdentityConfiguration } from "@/lib/authorization-servers/queries/invalidateIdentityConfiguration";
import { mcpServerVisibilityUpdateForm } from "@/lib/mcp-server-visibility";
import { useOAuthPopup } from "@/components/sessions/useOAuthPopup";
import { queryKeyRemoteSessionClient } from "@gram/client/react-query/remoteSessionClient";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type Dispatch,
} from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useSdkClient } from "@/contexts/Sdk";
import { useProject, useSession } from "@/contexts/Auth";
import { collectPageItems } from "@/components/sessions/collectPageItems";
import { firstPartyConnectUrl, getServerURL } from "@/lib/utils";
import { remoteSessionsTestServerConnection } from "@gram/client/funcs/remoteSessionsTestServerConnection";
import { unwrapAsync } from "@gram/client/types/fp";
import { isNotFoundError } from "@/lib/route-errors";
import { DEFAULT_USER_SESSION_LIMITS } from "@/lib/externalMcpUserSessions";
import {
  latticeScopes,
  scopesFor,
  usesAutomaticRegistration,
} from "@/pages/catalog/provider-setup/provider-data";
import {
  validate,
  ready,
  type Action,
  type State,
  type FieldName,
} from "@/pages/catalog/provider-setup/state";
import { GramError } from "@gram/client/models/errors/gramerror";
import type { McpServer } from "@gram/client/models/components/mcpserver";
import { invalidateAllGetMcpServer } from "@gram/client/react-query/getMcpServer";
import { invalidateAllRemoteSessions } from "@gram/client/react-query/remoteSessions";
import { invalidateAllRemoteSessionsCount } from "@gram/client/react-query/remoteSessionsCount";
import { invalidateAllUserSessionIssuer } from "@gram/client/react-query/userSessionIssuer";
import { invalidateAllRemoteSessionClients } from "@gram/client/react-query/remoteSessionClients";

import { invalidateAllMcpServers } from "@gram/client/react-query/mcpServers";
import { invalidateAllUserSessionIssuers } from "@gram/client/react-query/userSessionIssuers";
import { invalidateAllRemoteSessionClient } from "@gram/client/react-query/remoteSessionClient";
import {
  detectAuthorizationServer,
  issuerFormFromDraft,
} from "@/pages/sources/remote-mcp/detectAuthorizationServer";
import { serverIdentityAuthMethod } from "@/lib/authorization-servers/model/clientConfiguration";

const sameScopes = (
  left: readonly string[] | undefined,
  right: readonly string[],
) => {
  const a = [...new Set(left ?? [])].sort(),
    b = [...new Set(right)].sort();
  return a.length === b.length && a.every((scope, i) => scope === b[i]);
};

function savedClientIsCompatible(
  provider: State["provider"],
  client: {
    scope?: readonly string[] | undefined;
    tokenEndpointAuthMethod?: string | undefined;
  },
  requestedScopes: readonly string[],
  oktaAuthMethod: string | undefined,
): boolean {
  if (provider === "snowflake")
    return sameScopes(client.scope, requestedScopes);
  if (provider === "bigquery" || provider === "compute-engine")
    return (
      sameScopes(client.scope, requestedScopes) &&
      client.tokenEndpointAuthMethod !== undefined &&
      ["client_secret_basic", "client_secret_post"].includes(
        client.tokenEndpointAuthMethod,
      )
    );
  if (provider === "okta")
    return client.tokenEndpointAuthMethod === oktaAuthMethod;
  if (provider === "thoughtspot")
    return client.tokenEndpointAuthMethod === "client_secret_basic";
  if (provider === "gc-ai")
    return (
      client.tokenEndpointAuthMethod === "client_secret_basic" ||
      client.tokenEndpointAuthMethod === "client_secret_post"
    );
  if (provider === "netsuite")
    return (
      sameScopes(client.scope, ["mcp"]) &&
      client.tokenEndpointAuthMethod === "none"
    );
  return true;
}

const GC_AI_CONFIDENTIAL_AUTH_METHODS = [
  "client_secret_basic",
  "client_secret_post",
] as const;

class ConfigurationChanged extends Error {}

function recoveryFor(result: {
  status: string;
  code: string;
}): ProviderConnection["recovery"] {
  if (result.status === "authorization_required")
    return result.code === "scope_mismatch" ? "permissions" : "signin";
  if (result.status === "configuration_required")
    return result.code === "remote_user_identity_required"
      ? "settings"
      : "credentials";
}

const providers = {
  thoughtspot: {
    name: "ThoughtSpot",
    issuer: "https://agent.thoughtspot.app",
    authorizationEndpoint: "https://agent.thoughtspot.app/authorize",
    tokenEndpoint: "https://agent.thoughtspot.app/token",
  },
  omni: {
    name: "Omni",
    issuer: "https://callbacks.omniapp.co",
    authorizationEndpoint:
      "https://callbacks.omniapp.co/callback/mcp/oauth/authorize",
    tokenEndpoint: "https://callbacks.omniapp.co/callback/mcp/oauth/token",
  },
  "gc-ai": {
    name: "GC AI",
    issuer: "https://app.gc.ai/",
    authorizationEndpoint: "https://app.gc.ai/api/mcp/oauth/authorize",
    tokenEndpoint: "https://app.gc.ai/api/mcp/oauth/token",
  },
  hackerrank: {
    name: "HackerRank",
    issuer: "https://www.hackerrank.com/work/oauth/mcp",
    authorizationEndpoint:
      "https://www.hackerrank.com/work/oauth/mcp/authorize",
    tokenEndpoint: "https://www.hackerrank.com/work/oauth/mcp/token",
  },
  airtable: {
    name: "Airtable",
    issuer: "https://airtable.com/oauth2/v1",
    authorizationEndpoint: "https://airtable.com/oauth2/v1/authorize",
    tokenEndpoint: "https://airtable.com/oauth2/v1/token",
  },
  github: {
    name: "GitHub",
    issuer: "https://github.com/login/oauth",
    authorizationEndpoint: "https://github.com/login/oauth/authorize",
    tokenEndpoint: "https://github.com/login/oauth/access_token",
  },
  slack: {
    name: "Slack",
    issuer: "https://mcp.slack.com",
    authorizationEndpoint: "https://slack.com/oauth/v2_user/authorize",
    tokenEndpoint: "https://slack.com/api/oauth.v2.user.access",
  },
  clay: {
    name: "Clay",
    issuer: "https://api.clay.com",
    authorizationEndpoint: "https://app.clay.com/oauth/authorize",
    tokenEndpoint: "https://api.clay.com/oauth/token",
  },
  greenhouse: {
    name: "Greenhouse",
    issuer: "https://auth.greenhouse.io",
    authorizationEndpoint: "https://auth.greenhouse.io/authorize",
    tokenEndpoint: "https://auth.greenhouse.io/token",
  },
  lattice: {
    name: "Lattice",
    issuer: "https://api-auth.latticehq.com",
    authorizationEndpoint: "https://api-auth.latticehq.com/oauth2/auth",
    tokenEndpoint: "https://api-auth.latticehq.com/oauth2/token",
  },
};

type SelectedProviderConnection =
  | ReturnType<typeof salesforceConnection>
  | ReturnType<typeof snowflakeConnection>
  | ReturnType<typeof oktaConnection>
  | ReturnType<typeof bambooHRConnection>
  | ReturnType<typeof netSuiteConnection>
  | ReturnType<typeof pendoConnection>
  | ReturnType<typeof pigmentConnection>;
function selectedProviderConnection(
  provider: State["provider"],
  values: State["values"],
): SelectedProviderConnection {
  switch (provider) {
    case "okta":
      return oktaConnection(values);
    case "bamboohr":
      return bambooHRConnection(values);
    case "netsuite":
      return netSuiteConnection(values);
    case "snowflake":
      return snowflakeConnection(values);
    case "salesforce":
      return salesforceConnection(values);
    case "pendo":
      return pendoConnection(values);
    case "pigment":
      return pigmentConnection(values);
    case "airtable":
    case "hackerrank":
    case "gc-ai":
    case "omni":
    case "thoughtspot":
    case "github":
    case "slack":
    case "clay":
    case "greenhouse":
    case "lattice":
    case "bigquery":
    case "compute-engine":
      return null;
  }
}
function providerOAuthConfig(
  s: State,
  selected: SelectedProviderConnection,
): {
  name: string;
  issuer: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
} {
  if (selected) return selected;
  switch (s.provider) {
    case "salesforce":
      return salesforceLogin();
    case "bamboohr":
      return {
        name: "BambooHR",
        issuer: "https://bamboohr.invalid",
        authorizationEndpoint: "https://bamboohr.invalid/authorize",
        tokenEndpoint: "https://bamboohr.invalid/token",
      };
    case "okta":
      return {
        name: "Okta",
        issuer: "https://okta.invalid",
        authorizationEndpoint: "https://okta.invalid/oauth2/v1/authorize",
        tokenEndpoint: "https://okta.invalid/oauth2/v1/token",
      };
    case "netsuite":
      return {
        name: "NetSuite",
        issuer: "https://netsuite.invalid",
        authorizationEndpoint: "https://netsuite.invalid/authorize",
        tokenEndpoint: "https://netsuite.invalid/token",
      };
    case "snowflake":
      return {
        name: "Snowflake",
        issuer: "https://snowflake.invalid",
        authorizationEndpoint: "https://snowflake.invalid/oauth/authorize",
        tokenEndpoint: "https://snowflake.invalid/oauth/token-request",
      };
    case "bigquery":
      return bigQueryOAuth;
    case "compute-engine":
      return computeEngineOAuth;
    case "pendo":
      return pendoConnection({ pendoRegion: "us" })!;
    case "pigment":
      return {
        name: "Pigment",
        issuer: "https://pigment.invalid",
        authorizationEndpoint: "https://pigment.invalid/authorize",
        tokenEndpoint: "https://pigment.invalid/token",
      };
    case "airtable":
    case "hackerrank":
    case "gc-ai":
    case "omni":
    case "thoughtspot":
    case "github":
    case "slack":
    case "clay":
    case "greenhouse":
    case "lattice":
      return providers[s.provider];
  }
}
function providerScopes(provider: State["provider"], access: string): string[] {
  switch (provider) {
    case "bamboohr":
      return bambooHRScopes(access) ?? [];
    case "okta":
      // Leave the client unpinned so the existing sign-in flow discovers scopes.
      return [];
    case "netsuite":
      return ["mcp"];
    case "slack":
      return scopesFor({ values: { access } });
    case "salesforce":
      return salesforceScopes();
    case "snowflake":
      return ["session:role:all"];
    case "airtable":
    case "gc-ai":
    case "github":
    case "clay":
      return [];
    case "hackerrank":
      return ["mcp:hrw"];
    case "omni":
      return ["mcp:access"];
    case "thoughtspot":
    case "pendo":
    case "pigment":
      return [];
    case "greenhouse":
      return ["greenhouse:mcp_client"];
    case "lattice":
      return latticeScopes;
    case "bigquery":
      return [BIGQUERY_SCOPE];
    case "compute-engine":
      return [COMPUTE_ENGINE_SCOPE];
  }
}
function providerTokenMethods(provider: State["provider"]): string[] {
  switch (provider) {
    case "okta":
      return ["none", "client_secret_basic"];
    case "bamboohr":
      return ["client_secret_post"];
    case "netsuite":
      return ["none"];
    case "salesforce":
      return ["client_secret_post"];
    case "airtable":
      return ["none", "client_secret_basic"];
    case "gc-ai":
      return ["client_secret_basic", "client_secret_post"];
    case "lattice":
    case "clay":
    case "greenhouse":
    case "hackerrank":
      return ["none"];
    case "omni":
    case "pendo":
    case "pigment":
      return ["none", "client_secret_post"];
    case "thoughtspot":
      return ["client_secret_basic"];
    case "github":
    case "slack":
    case "snowflake":
    case "bigquery":
    case "compute-engine":
      return ["client_secret_post"];
  }
}
function sourceValues(
  provider: State["provider"],
  source: { url: string; instanceUrl?: string },
): Partial<State["values"]> {
  switch (provider) {
    case "okta":
      return oktaSelectionForUrl(source.url) ?? {};
    case "bamboohr":
      return bambooHRSelectionForUrl(source.url) ?? {};
    case "netsuite":
      return netSuiteSelectionForUrl(source.url) ?? {};
    case "snowflake":
      return snowflakeSelectionForUrl(source.url) ?? {};
    case "salesforce":
      return {
        salesforceDomain: "",
        ...salesforceSelectionForUrl(source.url),
        instanceUrl: source.instanceUrl ?? "",
      };
    case "pendo":
      return pendoSelectionForUrl(source.url) ?? {};
    case "pigment":
      return pigmentSelectionForUrl(source.url) ?? {};
    case "airtable":
    case "hackerrank":
    case "gc-ai":
    case "omni":
    case "thoughtspot":
    case "github":
    case "slack":
    case "clay":
    case "greenhouse":
    case "lattice":
    case "bigquery":
    case "compute-engine":
      return {};
  }
}

export type ProviderConnection = {
  next: () => void;
  signIn: () => void;
  testConnection: () => void;
  changeField: (change: { field: FieldName; value: string }) => void;
  dispatch: Dispatch<Exclude<Action, { type: "field" | "next" }>>;
  pending: "save" | "signin" | "test" | null;
  error: string | null;
  errorStep: "save" | "signin" | "test";
  toolCount: number | null;
  loading: boolean;
  callbackUrl?: string;
  savedClientId?: string;
  savedTokenEndpointAuthMethod?: string;
  recovery?:
    | "signin"
    | "credentials"
    | "settings"
    | "availability"
    | "permissions";
  retryLoad: () => void;
  cancelSignIn: () => void;
};

function connectionFailure(
  result: { status: string; code: string },
  action: "signin" | "test",
  name: string,
): string {
  if (result.code === "scope_mismatch")
    return "Slack is still granting write access. Remove write scopes and revoke the app’s existing authorization in Slack, then sign in again.";
  if (result.code === "authorization_header_conflict")
    return "Remove the saved Authorization header in identity settings before testing user identity.";
  if (result.status === "configuration_required")
    return "Review this server’s user identity settings before continuing.";
  if (result.status === "authorization_required")
    return `Sign in to ${name}, then test the connection again.`;
  return action === "signin"
    ? `Couldn’t verify ${name} sign-in. Try again.`
    : `Couldn’t test the ${name} connection. Review app permissions and try again.`;
}

// Shared setup actions use the management API; secrets and tokens are never progress state.
export function useProviderConnection(
  s: State,
  dispatch: Dispatch<Action>,
  server: McpServer,
  source?: { url: string; instanceUrl?: string },
  onConfigured?: () => Promise<void>,
): ProviderConnection {
  const providerKey = s.provider;
  if (providerKey === "salesforce" && source?.instanceUrl)
    source = {
      ...source,
      instanceUrl: salesforceInstance(source.instanceUrl) ?? source.instanceUrl,
    };
  const configurableSource = [
    "salesforce",
    "snowflake",
    "okta",
    "bamboohr",
    "netsuite",
    "pendo",
    "pigment",
  ].includes(providerKey);
  const selectedConnection = selectedProviderConnection(providerKey, s.values);
  const config = providerOAuthConfig(s, selectedConnection);
  const name = config.name;
  const access =
    providerKey === "bamboohr"
      ? s.values.bambooHREntityScopes
      : s.values.access;
  const requestedScopes = useMemo(
    () => providerScopes(providerKey, access),
    [access, providerKey],
  );
  const oktaAuthMethod =
    providerKey === "okta" ? oktaConnection(s.values)?.authMethod : undefined;
  const sdk = useSdkClient();
  const session = useSession();
  const [pigmentIssuer, setPigmentIssuer] = useState<string | null>(null);
  const [pigmentDiscoveryFailed, setPigmentDiscoveryFailed] = useState(false);
  const project = useProject();
  const queryClient = useQueryClient();
  const [phase, setPhase] = useState<
    "idle" | "saving" | "preparing-signin" | "awaiting-signin" | "testing"
  >("idle");
  const [failure, setFailure] = useState<{
    step: ProviderConnection["errorStep"];
    message: string;
    recovery?: ProviderConnection["recovery"];
  } | null>(null);
  const [toolCount, setToolCount] = useState<number | null>(null);
  const pending =
    phase === "idle"
      ? null
      : phase === "saving"
        ? "save"
        : phase === "testing"
          ? "test"
          : "signin";
  const preparing = phase === "saving" || phase === "preparing-signin";
  const fail = (
    step: ProviderConnection["errorStep"],
    message: string,
    recovery?: ProviderConnection["recovery"],
  ) => setFailure({ step, message, recovery });
  const checkOnReturn = useRef<() => void>(() => {});
  const {
    cancel: cancelPopup,
    isClosed: isPopupClosed,
    open: openPopup,
  } = useOAuthPopup(() => checkOnReturn.current());
  const generation = useRef(0);
  const activeSave = useRef<number | null>(null);
  const hydrated = useRef(false);
  const appliedSource = useRef(source ? { ...source } : undefined);
  const observedSource = useRef({ ...source, id: server.remoteMcpServerId });
  const pigmentDiscoveryTarget =
    providerKey === "pigment" &&
    selectedConnection &&
    server.remoteMcpServerId &&
    source?.url === selectedConnection.url
      ? `${server.remoteMcpServerId}:${source.url}`
      : null;
  const discoverPigmentIssuer = useCallback(async () => {
    if (!pigmentDiscoveryTarget || !server.remoteMcpServerId) {
      setPigmentIssuer(null);
      setPigmentDiscoveryFailed(false);
      return;
    }
    try {
      // Reopening setup only needs the issuer used by the saved credential.
      // Keep this lookup read-only; DCR capability refresh belongs to Save.
      const detected = await detectAuthorizationServer(
        sdk,
        server.remoteMcpServerId,
      );
      if (detected.kind === "unavailable") {
        setPigmentDiscoveryFailed(true);
        return;
      }
      setPigmentIssuer(
        detected.kind === "existing"
          ? detected.issuer.issuer
          : detected.draft.issuer,
      );
      setPigmentDiscoveryFailed(false);
    } catch {
      setPigmentDiscoveryFailed(true);
    }
  }, [pigmentDiscoveryTarget, sdk, server.remoteMcpServerId]);
  useEffect(() => {
    void discoverPigmentIssuer();
  }, [discoverPigmentIssuer]);
  useEffect(() => {
    if (!configurableSource || !source) return;
    const previous = observedSource.current;
    const id = server.remoteMcpServerId;
    const changed =
      previous.id !== id ||
      previous.url !== source.url ||
      (previous.instanceUrl ?? "") !== (source.instanceUrl ?? "");
    if (changed) {
      observedSource.current = { ...source, id };
      const applied = appliedSource.current;
      // URL and header queries can refresh separately after our own writes.
      const ownRefresh =
        previous.id === id &&
        applied &&
        [previous.url, applied.url].includes(source.url) &&
        [previous.instanceUrl ?? "", applied.instanceUrl ?? ""].includes(
          source.instanceUrl ?? "",
        );
      if (!ownRefresh) {
        generation.current++;
        cancelPopup();
        if (activeSave.current === null) setPhase("idle");
        setToolCount(null);
        setFailure(null);
        appliedSource.current = { ...source };
        dispatch({
          type: "source",
          values: sourceValues(providerKey, source),
          sourceFingerprint: providerSourceFingerprint(id, source),
        });
        return;
      }
    }
    if (!s.sourceFingerprint && appliedSource.current)
      dispatch({
        type: "connection",
        sourceFingerprint: providerSourceFingerprint(id, appliedSource.current),
      });
  }, [
    providerKey,
    configurableSource,
    server.remoteMcpServerId,
    source,
    s.sourceFingerprint,
    dispatch,
    cancelPopup,
  ]);
  useEffect(
    () => () => {
      generation.current++;
      cancelPopup();
    },
    [cancelPopup],
  );
  const credentialIssuer =
    providerKey === "pigment" && pigmentIssuer ? pigmentIssuer : config.issuer;
  useEffect(() => {
    if (providerKey !== "pigment") return;
    hydrated.current = false;
    observedClient.current = null;
  }, [pigmentIssuer, providerKey]);
  const targetKey = JSON.stringify([
    project.id,
    server.id,
    server.userSessionIssuerId,
    server.remoteMcpServerId,
    server.environmentId,
    server.updatedAt,
    ...(providerKey === "salesforce"
      ? [config.issuer]
      : configurableSource
        ? [config.issuer, source?.url, source?.instanceUrl]
        : []),
  ]);
  const currentTarget = useRef(targetKey);
  const observedClient = useRef<string | null>(null);
  const [loadedTarget, setLoadedTarget] = useState(targetKey);
  const configuration = useServerClientConfiguration(
    server.id,
    credentialIssuer,
    usesAutomaticRegistration(providerKey),
    providerKey === "gc-ai" ? GC_AI_CONFIDENTIAL_AUTH_METHODS : undefined,
  );
  const loadConfiguration = configuration.refetch;
  const status = {
    ...configuration,
    isSuccess: loadedTarget === targetKey && configuration.isSuccess,
    isLoading: loadedTarget !== targetKey || configuration.isLoading,
  };
  useEffect(() => {
    if (currentTarget.current === targetKey) return;
    currentTarget.current = targetKey;
    void loadConfiguration()
      .finally(() => {
        if (currentTarget.current === targetKey) setLoadedTarget(targetKey);
      })
      .catch(() => {});
    hydrated.current = false;
    observedClient.current = null;
    generation.current++;
    setToolCount(null);
    cancelPopup();
    setPhase(activeSave.current === null ? "idle" : "saving");
    dispatch({
      type: "connection",
      saved: false,
      authorized: false,
      tested: false,
    });
  }, [targetKey, dispatch, loadConfiguration, cancelPopup]);
  useEffect(() => {
    if (!status.isSuccess) return;
    const fingerprint = JSON.stringify(
      providerKey === "netsuite" || providerKey === "gc-ai"
        ? [
            status.data?.client.id,
            status.data?.client.scope,
            status.data?.client.tokenEndpointAuthMethod,
            status.data?.client.updatedAt,
          ]
        : [
            status.data?.client.id,
            status.data?.client.scope,
            status.data?.client.updatedAt,
          ],
    );
    if (
      observedClient.current !== null &&
      observedClient.current !== fingerprint
    ) {
      setToolCount(null);
      const refreshedClientCompatible =
        !!status.data &&
        savedClientIsCompatible(
          providerKey,
          status.data.client,
          requestedScopes,
          oktaAuthMethod,
        );
      dispatch({
        type: "connection",
        authorized: false,
        tested: false,
        ...(providerKey === "gc-ai" && status.data
          ? {
              saved: refreshedClientCompatible,
              configChanged: !refreshedClientCompatible,
            }
          : {}),
        ...(providerKey === "airtable"
          ? {
              saved: !!status.data && !status.data.client.clientIdMetadataUri,
            }
          : !status.data
            ? { saved: false }
            : {}),
        ...([
          "snowflake",
          "okta",
          "netsuite",
          "bigquery",
          "compute-engine",
        ].includes(providerKey) &&
        status.data &&
        !refreshedClientCompatible
          ? { saved: false, configChanged: true }
          : {}),
      });
      if (!preparing) {
        generation.current++;
        cancelPopup();
        setPhase("idle");
      }
    }
    observedClient.current = fingerprint;
  }, [
    status.isSuccess,
    status.data,
    preparing,
    dispatch,
    cancelPopup,
    providerKey,
    requestedScopes,
    oktaAuthMethod,
  ]);
  useEffect(() => {
    if (!status.isSuccess || hydrated.current) return;
    if (providerKey === "okta" && status.data && !s.configChanged) {
      const savedAppType =
        status.data.client.tokenEndpointAuthMethod === "none"
          ? "native"
          : "web";
      dispatch({
        type: "field",
        field: "oktaAppType",
        value: savedAppType,
        source: "configuration",
      });
      if (s.values.oktaAppType !== savedAppType) return;
    }
    if (providerKey === "bamboohr" && status.data && !s.configChanged) {
      const savedEntityScopes = status.data.client.scope?.filter(
        (scope) => scope !== "mcp" && scope !== "offline_access",
      );
      const savedScopeDraft = savedEntityScopes?.join(" ") ?? "";
      if (
        bambooHREntityScopes(savedScopeDraft) &&
        s.values.bambooHREntityScopes !== savedScopeDraft
      ) {
        dispatch({
          type: "field",
          field: "bambooHREntityScopes",
          value: savedScopeDraft,
          source: "configuration",
        });
        return;
      }
    }
    hydrated.current = true;
    const sourceChanged =
      configurableSource &&
      !!selectedConnection &&
      (selectedConnection.url !== appliedSource.current?.url ||
        ("instanceUrl" in selectedConnection
          ? (selectedConnection.instanceUrl ?? "")
          : "") !== (appliedSource.current?.instanceUrl ?? ""));
    if (
      status.data &&
      (!configurableSource ||
        (providerKey === "pendo" && !!selectedConnection) ||
        (!s.configChanged && selectedConnection && !sourceChanged))
    ) {
      if (providerKey === "slack" && !s.accessChosen)
        dispatch({
          type: "field",
          field: "access",
          source: "configuration",
          value: status.data.client.scope?.includes("chat:write")
            ? "all"
            : "read",
        });
      const scopeMismatch =
        (providerKey === "snowflake" || s.accessChosen) &&
        !sameScopes(status.data.client.scope, requestedScopes);
      const clientCompatible = savedClientIsCompatible(
        providerKey,
        status.data.client,
        requestedScopes,
        oktaAuthMethod,
      );
      dispatch({
        type: "connection",
        saved:
          (providerKey !== "airtable" ||
            !status.data.client.clientIdMetadataUri) &&
          clientCompatible,
        authorized: false,
        tested: false,
        configChanged: sourceChanged || scopeMismatch || !clientCompatible,
      });
    }
  }, [
    status.isSuccess,
    status.data,
    dispatch,
    providerKey,
    s.accessChosen,
    s.values.oktaAppType,
    s.values,
    requestedScopes,
    selectedConnection,
    configurableSource,
    s.configChanged,
    oktaAuthMethod,
  ]);

  const revokeSessions = useCallback(
    async (items: { id: string }[], run = generation.current) => {
      if (!items.length) return;
      try {
        for (const item of items) {
          if (generation.current !== run)
            throw new Error("Setup target changed");
          await sdk.remoteSessions.revoke({ id: item.id });
        }
      } finally {
        await Promise.all([
          invalidateAllRemoteSessions(queryClient),
          invalidateAllRemoteSessionsCount(queryClient),
        ]);
      }
    },
    [sdk, queryClient],
  );

  const prepareProviderSource = useCallback(
    async (
      run: number,
      write: boolean,
      registerRollback?: (rollback: () => Promise<void>) => void,
    ) => {
      if (!configurableSource) return;
      const selected = selectedProviderConnection(providerKey, s.values);
      const selectedInstance =
        selected && "instanceUrl" in selected
          ? selected.instanceUrl
          : undefined;
      const id = server.remoteMcpServerId;
      if (!selected || !id) throw new ConfigurationChanged();
      const target = await sdk.mcpServers.get({ id: server.id });
      if (
        generation.current !== run ||
        target.remoteMcpServerId !== id ||
        target.environmentId !== server.environmentId ||
        target.userSessionIssuerId !== server.userSessionIssuerId
      )
        throw new ConfigurationChanged();
      const upstream = await sdk.remoteMcp.getServer({ id });
      if (generation.current !== run) throw new ConfigurationChanged();
      const { headers } = await sdk.remoteMcp.listServerHeaders({
        remoteMcpServerId: id,
      });
      if (generation.current !== run) throw new ConfigurationChanged();
      if (
        headers.some((header) => header.name.toLowerCase() === "authorization")
      )
        throw new ConfigurationChanged();
      const { header: instance, instanceUrl: currentInstance } =
        providerKey === "salesforce"
          ? salesforceInstanceConfiguration(headers)
          : { header: undefined, instanceUrl: "" };
      const expected = appliedSource.current;
      if (
        !expected ||
        upstream.url !== expected.url ||
        currentInstance !== (expected.instanceUrl ?? "")
      )
        throw new ConfigurationChanged();
      const changeUrl = upstream.url !== selected.url;
      const changeInstance = currentInstance !== (selectedInstance ?? "");
      if (!changeUrl && !changeInstance) return;
      if (!write) throw new ConfigurationChanged();
      const { mcpServers } = await sdk.mcpServers.list();
      if (generation.current !== run) throw new ConfigurationChanged();
      if (
        mcpServers.some(
          (item) => item.id !== server.id && item.remoteMcpServerId === id,
        )
      )
        throw new ConfigurationChanged();
      const originalSource = {
        url: upstream.url,
        instanceUrl: currentInstance,
      };
      if (providerKey === "salesforce" || providerKey === "pigment")
        registerRollback?.(async () => {
          if (generation.current !== run) throw new ConfigurationChanged();
          const latestTarget = await sdk.mcpServers.get({ id: server.id });
          const latestRemote = await sdk.remoteMcp.getServer({ id });
          const latestHeaders =
            providerKey === "salesforce"
              ? await sdk.remoteMcp.listServerHeaders({ remoteMcpServerId: id })
              : { headers: [] };
          const latestInstance =
            providerKey === "salesforce"
              ? salesforceInstanceConfiguration(latestHeaders.headers)
              : { header: undefined, instanceUrl: "" };
          const latestLinks = await sdk.mcpServers.list();
          const applied = appliedSource.current;
          if (
            generation.current !== run ||
            latestLinks.mcpServers.some(
              (item) => item.id !== server.id && item.remoteMcpServerId === id,
            ) ||
            latestTarget.remoteMcpServerId !== id ||
            latestTarget.environmentId !== server.environmentId ||
            !applied ||
            latestRemote.url !== applied.url ||
            (providerKey === "salesforce" &&
              latestInstance.instanceUrl !== (applied.instanceUrl ?? ""))
          )
            throw new ConfigurationChanged();
          if (latestRemote.url !== originalSource.url) {
            await sdk.remoteMcp.updateServer({
              updateServerForm: { id, url: originalSource.url },
            });
            appliedSource.current = {
              ...appliedSource.current!,
              url: originalSource.url,
            };
          }
          if (
            providerKey === "salesforce" &&
            latestInstance.instanceUrl !== originalSource.instanceUrl
          ) {
            if (instance) {
              const form = {
                name: instance.name,
                description: instance.description,
                value: instance.value,
                isRequired: instance.isRequired,
                isSecret: false,
              };
              if (latestInstance.header)
                await sdk.remoteMcp.updateServerHeader({
                  updateServerHeaderForm: {
                    ...form,
                    id: latestInstance.header.id,
                  },
                });
              else
                await sdk.remoteMcp.createServerHeader({
                  createServerHeaderForm: { ...form, remoteMcpServerId: id },
                });
            } else if (latestInstance.header)
              await sdk.remoteMcp.deleteServerHeader({
                id: latestInstance.header.id,
              });
          }
          appliedSource.current = originalSource;
          dispatch({
            type: "connection",
            sourceFingerprint: providerSourceFingerprint(id, originalSource),
          });
        });
      if (changeInstance) {
        if (selectedInstance) {
          const form = {
            name: instance?.name ?? salesforceInstanceHeader,
            description: instance?.description,
            value: selectedInstance,
            isRequired: true,
            isSecret: false,
          };
          if (instance)
            await sdk.remoteMcp.updateServerHeader({
              updateServerHeaderForm: { ...form, id: instance.id },
            });
          else
            await sdk.remoteMcp.createServerHeader({
              createServerHeaderForm: { ...form, remoteMcpServerId: id },
            });
        } else if (instance)
          await sdk.remoteMcp.deleteServerHeader({ id: instance.id });
        if (generation.current !== run) throw new ConfigurationChanged();
        // Retain completed writes so a failed later operation can be retried.
        appliedSource.current = {
          ...expected,
          instanceUrl: selectedInstance ?? "",
        };
        dispatch({
          type: "connection",
          sourceFingerprint: providerSourceFingerprint(
            id,
            appliedSource.current,
          ),
        });
      }
      if (generation.current !== run) throw new ConfigurationChanged();
      if (changeUrl) {
        await sdk.remoteMcp.updateServer({
          updateServerForm: { id, url: selected.url },
        });
        if (generation.current !== run) throw new ConfigurationChanged();
        appliedSource.current = {
          url: selected.url,
          instanceUrl: selectedInstance ?? "",
        };
        dispatch({
          type: "connection",
          sourceFingerprint: providerSourceFingerprint(
            id,
            appliedSource.current,
          ),
        });
      }
      if (generation.current !== run) throw new ConfigurationChanged();
    },
    [
      providerKey,
      configurableSource,
      s.values,
      server.id,
      server.remoteMcpServerId,
      server.environmentId,
      server.userSessionIssuerId,
      sdk,
      dispatch,
    ],
  );

  const checkConnection = useCallback(async () => {
    const run = generation.current;
    await prepareProviderSource(run, false);
    const result = await unwrapAsync(
      remoteSessionsTestServerConnection(
        sdk,
        { testServerConnectionRequestBody: { mcpServerId: server.id } },
        {
          projectSlugHeaderGramProject: project.slug,
          sessionHeaderGramSession: session.session,
        },
        { timeoutMs: 30000 },
      ),
    );
    // Slack scopes are additive. Never accept a returned write grant as read-only.
    if (
      providerKey === "slack" &&
      result.status === "ready" &&
      s.values.access === "read" &&
      status.data?.client.id
    ) {
      const sessions = await collectPageItems(
        sdk.remoteSessions.list({
          remoteSessionClientId: status.data.client.id,
        }),
      );
      const broader = sessions.filter(
        (item) =>
          item.userSessionIssuerId === server.userSessionIssuerId &&
          item.scopes?.some((scope) => scope.includes(":write")),
      );
      if (broader.length) {
        await revokeSessions(broader, run);
        return {
          status: "authorization_required" as const,
          code: "scope_mismatch",
          message: "",
          toolCount: undefined,
        };
      }
    }
    return result;
  }, [
    sdk,
    server.id,
    server.userSessionIssuerId,
    project.slug,
    session.session,
    s.values.access,
    providerKey,
    status.data?.client.id,
    revokeSessions,
    prepareProviderSource,
  ]);

  useEffect(() => {
    if (phase !== "awaiting-signin") return;
    let active = true;
    let checking = false;
    const check = async () => {
      if (checking) return;
      checking = true;
      try {
        const result = await checkConnection();
        if (!active) return;
        const authorized =
          result.status === "ready" && result.toolCount != null;
        dispatch({ type: "connection", authorized, tested: false });
        if (authorized) {
          setPhase("idle");
          setFailure(null);
        } else if (result.code === "scope_mismatch") {
          cancelPopup();
          setPhase("idle");
          fail(
            "signin",
            connectionFailure(result, "signin", name),
            "permissions",
          );
        } else if (result.status !== "authorization_required") {
          setPhase("idle");
          fail(
            "signin",
            connectionFailure(result, "signin", name),
            result.status === "configuration_required" ? "settings" : undefined,
          );
        } else if (isPopupClosed()) {
          setPhase("idle");
          fail(
            "signin",
            `${name} sign-in did not finish. Try signing in again.`,
          );
        }
      } catch {
        if (!active) return;
        setPhase("idle");
        fail("signin", `Couldn’t check ${name} sign-in. Try again.`);
      } finally {
        checking = false;
      }
    };
    void check();
    const timer = window.setInterval(() => void check(), 2000);
    const timeout = window.setTimeout(
      () => {
        active = false;
        generation.current++;
        cancelPopup();
        setPhase("idle");
        fail("signin", `${name} sign-in timed out. Try signing in again.`);
      },
      5 * 60 * 1000,
    );
    checkOnReturn.current = () => void check();
    return () => {
      active = false;
      window.clearInterval(timer);
      window.clearTimeout(timeout);
      checkOnReturn.current = () => {};
    };
  }, [phase, name, checkConnection, dispatch, cancelPopup, isPopupClosed]);

  // Revoke before changing scopes: a failed update must not leave a broader
  // grant usable, and verification must wait until both operations finish.
  const syncPermissions = async (scopes: string[]) => {
    const run = generation.current;
    const saved = await loadConfiguration();
    if (generation.current !== run) throw new Error("Setup target changed");
    if (!saved) throw new Error("Saved app configuration is missing");
    if (saved.client.id !== status.data?.client.id) {
      throw new ConfigurationChanged();
    }
    const changing = !sameScopes(saved.client.scope, scopes);
    const readOnly = !scopes.some((scope) => scope.includes(":write"));
    if (!changing && !readOnly) return;
    if (saved.serverCount > 1 && changing) {
      throw new ConfigurationChanged();
    }
    const sessions = await collectPageItems(
      sdk.remoteSessions.list({
        remoteSessionClientId: saved.client.id,
      }),
    );
    if (generation.current !== run) throw new Error("Setup target changed");
    await revokeSessions(
      sessions.filter(
        (item) =>
          item.userSessionIssuerId === server.userSessionIssuerId &&
          (changing || item.scopes?.some((scope) => scope.includes(":write"))),
      ),
    );
    if (generation.current !== run) throw new Error("Setup target changed");
    if (!changing) return;
    const updatedClient = await sdk.remoteSessionClients.update({
      updateRemoteSessionClientForm: { id: saved.client.id, scope: scopes },
    });
    if (generation.current !== run) throw new Error("Setup target changed");
    const updated = {
      ...saved,
      client: updatedClient ?? { ...saved.client, scope: scopes },
    };
    observedClient.current = JSON.stringify([
      updated.client.id,
      updated.client.scope,
      updated.client.updatedAt,
    ]);
    queryClient.setQueryData(
      queryKeyRemoteSessionClient({ id: updated.client.id }),
      updated.client,
    );
    await Promise.all([
      invalidateAllRemoteSessionClients(queryClient),
      invalidateAllRemoteSessionClient(queryClient),
    ]);
  };

  const updatePermissions = async (scopes: string[]) => {
    const run = generation.current;
    setPhase("saving");
    try {
      await syncPermissions(scopes);
      return generation.current === run;
    } catch (err) {
      if (generation.current === run)
        fail(
          "save",
          "Couldn’t update Slack permissions. Select Continue to retry.",
          err instanceof ConfigurationChanged ? "settings" : undefined,
        );
      return false;
    } finally {
      setPhase("idle");
    }
  };

  const save = async () => {
    if (activeSave.current !== null) return;
    const run = generation.current;
    // Persist a pending Pendo region before requiring its region-specific
    // credential, so identity settings can discover the destination issuer.
    if (providerKey === "pendo" && s.configChanged && !s.saved) {
      setPhase("saving");
      try {
        await prepareProviderSource(run, true);
      } catch {
        if (generation.current === run)
          fail(
            "save",
            `Couldn’t save the ${name} connection. Review the selected region and try again.`,
            "settings",
          );
        return;
      } finally {
        if (generation.current === run) setPhase("idle");
      }
    }
    // Automatic registration is owned by the install and credential flows.
    // These wizards only reuse a matching enabled client; they never create one.
    if (
      usesAutomaticRegistration(providerKey) &&
      providerKey !== "pigment" &&
      !s.saved
    ) {
      const airtableCimd =
        providerKey === "airtable" && !!status.data?.client.clientIdMetadataUri;
      const message =
        providerKey === "clay"
          ? "Clay automatic registration is not ready. Open identity settings and turn on the matching Clay credential, or add one with Dynamic Client Registration (DCR), then return to Setup."
          : providerKey === "airtable"
            ? airtableCimd
              ? "This Airtable credential uses a Client ID Metadata Document (CIMD), which Airtable may reject. In Settings, open Sign-in > Credentials, turn off this CIMD credential, and turn on a matching DCR credential or add one with Each person’s own account > New from scratch > Dynamic Client Registration (DCR). Then return to Setup."
              : "Airtable registration is not ready. In Settings, open Sign-in > Credentials and turn on a matching DCR credential, or add one with Each person’s own account > New from scratch > Dynamic Client Registration (DCR), then return to Setup."
            : providerKey === "hackerrank"
              ? "HackerRank automatic registration is not ready. Open identity settings and turn on the matching HackerRank credential, or add one with Dynamic Client Registration (DCR), then return to Setup."
              : providerKey === "gc-ai"
                ? "GC AI automatic registration is not ready. Open identity settings and turn on the matching GC AI credential, or add one with confidential Dynamic Client Registration (DCR), then return to Setup."
                : providerKey === "omni"
                  ? "Omni automatic registration is not ready. Open identity settings and turn on the matching Omni credential, or add one with Client ID Metadata Document (CIMD) or Dynamic Client Registration (DCR), then return to Setup."
                  : providerKey === "pendo"
                    ? "Pendo automatic registration is not ready. Open identity settings and turn on a credential whose issuer matches the selected Pendo region, or add one with Client ID Metadata Document (CIMD), then return to Setup."
                    : "Greenhouse automatic setup is not ready. Open identity settings and turn on the matching Greenhouse credential. If none exists, add a credential there, then return to Setup.";
      fail("save", message, "settings");
      return;
    }
    if (s.saved && !s.values.clientId && !s.values.clientSecret) {
      if (usesAutomaticRegistration(providerKey)) {
        let current;
        setPhase("saving");
        try {
          current = await sdk.mcpServers.get({ id: server.id });
        } catch {
          if (generation.current === run)
            fail(
              "save",
              `Couldn’t check ${name} server availability. Select Continue to try again.`,
            );
          return;
        } finally {
          if (generation.current === run) setPhase("idle");
        }
        if (generation.current !== run) return;
        if (current.visibility === "disabled") {
          fail(
            "save",
            `The ${name} credential is ready, but this server is disabled. In Settings, open General, set Availability to Enabled, and save before signing in.`,
            "availability",
          );
          return;
        }
      }
      if (configurableSource) {
        setPhase("saving");
        try {
          await prepareProviderSource(run, true);
        } catch {
          if (generation.current === run)
            fail(
              "save",
              `Couldn’t save the ${name} connection. Review the selected region and try again.`,
              "settings",
            );
          return;
        } finally {
          if (generation.current === run) setPhase("idle");
        }
      }
      if (onConfigured) {
        setPhase("saving");
        setFailure(null);
        try {
          await onConfigured();
        } catch {
          if (generation.current === run)
            fail(
              "save",
              `Couldn’t finish the ${name} connection. Try saving again.`,
            );
          return;
        } finally {
          setPhase("idle");
        }
      }
      if (generation.current === run) dispatch({ type: "goto", step: "test" });
      return;
    }
    if (Object.keys(validate(s)).length) {
      dispatch({ type: "next" });
      return;
    }
    activeSave.current = run;
    setPhase("saving");
    setFailure(null);
    if (configurableSource)
      dispatch({ type: "connection", configChanged: true });
    let rollbackSource: (() => Promise<void>) | undefined;
    let identityCommitted = false;
    let resolvedPigmentIssuer: string | undefined;
    try {
      await prepareProviderSource(run, true, (rollback) => {
        rollbackSource = rollback;
      });
      if (generation.current !== run) return;
      let current = await sdk.mcpServers.get({ id: server.id });
      if (generation.current !== run) return;
      const issuer = current.userSessionIssuerId
        ? await sdk.userSessionIssuers.get({ id: current.userSessionIssuerId })
        : undefined;
      if (generation.current !== run) return;
      if (!issuer?.projectId) {
        // Catalog installs can share the organization's issuer. Keep this server's
        // app binding on a dedicated issuer before saving its credentials.
        const slug = `${providerKey}-setup-${server.id.slice(-12)}`;
        let isolated;
        try {
          isolated = await sdk.userSessionIssuers.get({ slug });
        } catch (err) {
          if (!isNotFoundError(err)) throw err;
        }
        if (generation.current !== run) return;
        isolated ??= await sdk.userSessionIssuers.create({
          createUserSessionIssuerForm: {
            slug,
            ...DEFAULT_USER_SESSION_LIMITS,
            authnChallengeMode: "interactive",
          },
        });
        if (generation.current !== run) return;
        current = await sdk.mcpServers.update({
          updateMcpServerForm: {
            ...mcpServerVisibilityUpdateForm(current, current.visibility),
            userSessionIssuerId: isolated.id,
          },
        });
      }
      let provider;
      let discoveredPigmentProvider;
      if (providerKey === "pigment") {
        if (!current.remoteMcpServerId) throw new ConfigurationChanged();
        const detected = await detectAuthorizationServer(
          sdk,
          current.remoteMcpServerId,
          { requireRegistrationEndpoint: true },
        );
        if (detected.kind === "unavailable")
          throw new Error("Pigment OAuth discovery is unavailable.");
        if (detected.kind === "existing") {
          provider = detected.issuer;
          resolvedPigmentIssuer = detected.issuer.issuer;
        } else {
          discoveredPigmentProvider = detected.draft;
          resolvedPigmentIssuer = detected.draft.issuer;
        }
      } else {
        try {
          provider = await sdk.remoteSessionIssuers.get({
            issuer: config.issuer,
          });
        } catch (err) {
          if (!isNotFoundError(err)) throw err;
        }
      }
      if (generation.current !== run) return;
      // Re-read immediately before committing: another editor may have changed
      // the identity while provider metadata was loading.
      const latest = await sdk.mcpServers.get({ id: server.id });
      if (generation.current !== run) return;
      if (
        latest.userSessionIssuerId !== current.userSessionIssuerId ||
        latest.remoteMcpServerId !== current.remoteMcpServerId ||
        latest.environmentId !== current.environmentId
      ) {
        throw new ConfigurationChanged();
      }
      const issuerDigest =
        configurableSource && !provider
          ? Array.from(
              new Uint8Array(
                await crypto.subtle.digest(
                  "SHA-256",
                  new TextEncoder().encode(config.issuer),
                ),
              ),
            )
              .slice(0, 8)
              .map((byte) => byte.toString(16).padStart(2, "0"))
              .join("")
          : "";
      if (generation.current !== run) return;
      const result = await sdk.remoteSessions.commitServerIdentityConfiguration(
        {
          commitServerIdentityConfigurationForm: {
            mcpServerId: server.id,
            targetServerOnly: true,
            providerId: provider?.id,
            createProvider: provider
              ? undefined
              : discoveredPigmentProvider
                ? issuerFormFromDraft(
                    discoveredPigmentProvider,
                    `${providerKey}-${server.id.slice(0, 8)}`,
                  )
                : {
                    issuer: config.issuer,
                    slug: `${providerKey}-${server.id.slice(0, 8)}${issuerDigest ? `-${issuerDigest}` : ""}`,
                    name,
                    authorizationEndpoint: config.authorizationEndpoint,
                    tokenEndpoint: config.tokenEndpoint,
                    authorizationResponseIssParameterSupported:
                      providerKey === "github" ||
                      providerKey === "bigquery" ||
                      providerKey === "compute-engine",
                    tokenEndpointAuthMethodsSupported:
                      providerTokenMethods(providerKey),
                    responseTypesSupported: ["code"],
                    codeChallengeMethodsSupported: ["S256"],
                    grantTypesSupported: [
                      "authorization_code",
                      "refresh_token",
                    ],
                  },
            clientMode: providerKey === "pigment" ? "auto" : "manual",
            registrationMethod: providerKey === "pigment" ? "dcr" : undefined,
            clientConfiguration: {
              clientId:
                providerKey === "pigment"
                  ? undefined
                  : s.values.clientId.trim(),
              clientSecret:
                providerKey === "lattice" ||
                (providerKey === "okta" && s.values.oktaAppType === "native") ||
                providerKey === "netsuite" ||
                providerKey === "pigment"
                  ? undefined
                  : s.values.clientSecret.trim(),
              tokenEndpointAuthMethod:
                providerKey === "pigment"
                  ? serverIdentityAuthMethod(
                      provider?.tokenEndpointAuthMethodsSupported ??
                        discoveredPigmentProvider?.tokenEndpointAuthMethodsSupported ??
                        [],
                    )
                  : providerKey === "lattice"
                    ? "none"
                    : providerKey === "thoughtspot"
                      ? "client_secret_basic"
                      : (selectedConnection?.authMethod ??
                        "client_secret_post"),
              scope: providerKey === "okta" ? undefined : requestedScopes,
            },
          },
        },
      );
      if (result.status !== "registered" && result.status !== "linked")
        throw new Error(`Couldn’t save ${name} app credentials.`);
      if (providerKey === "pigment" && result.status === "linked")
        throw new Error(
          "Pigment reused the existing client instead of registering a new one.",
        );
      identityCommitted = true;
      if (generation.current !== run) return;
      // A disabled catalog install must serve its private OAuth endpoint before sign-in.
      if (current.visibility === "disabled")
        await sdk.mcpServers.update({
          updateMcpServerForm: {
            ...mcpServerVisibilityUpdateForm(current, "private"),
          },
        });
      if (generation.current !== run) return;
      // Native account-specific sources can finish their existing catalog
      // handoff only after provider configuration is committed.
      try {
        await onConfigured?.();
      } catch {
        if (generation.current === run)
          fail(
            "save",
            `${name} credentials were saved, but the connection handoff couldn’t be finished. Try again.`,
          );
        return;
      }
      if (generation.current !== run) return;
      dispatch({ type: "field", field: "clientId", value: "" });
      dispatch({ type: "field", field: "clientSecret", value: "" });
      dispatch({
        type: "connection",
        saved: true,
        authorized: false,
        tested: false,
        ...(configurableSource ? { configChanged: false } : {}),
      });
      dispatch({ type: "goto", step: "test" });
      await Promise.all([
        status.refetch(),
        invalidateIdentityConfiguration(queryClient),
        invalidateAllGetMcpServer(queryClient),
        invalidateAllMcpServers(queryClient),
        invalidateAllUserSessionIssuers(queryClient),
        invalidateAllUserSessionIssuer(queryClient),
      ]);
    } catch (err) {
      if (generation.current !== run) return;
      if (!identityCommitted && rollbackSource) {
        try {
          await rollbackSource();
        } catch {
          fail(
            "save",
            providerKey === "pigment"
              ? "Pigment connection settings may be partially saved. Review the Remote URL in identity settings before retrying."
              : "Salesforce connection settings may be partially saved. Review the Remote URL and MCP-Instance-URL in identity settings before retrying credentials.",
            "settings",
          );
          return;
        }
      }
      if (err instanceof SalesforceInstanceConfigurationError) {
        fail("save", err.message, "settings");
        return;
      }
      const identityConflict =
        err instanceof ConfigurationChanged ||
        (err instanceof GramError && err.statusCode === 409);
      fail(
        "save",
        identityConflict
          ? "Review this server’s identity settings before saving these app credentials."
          : `Couldn’t save ${name} credentials. Check the app details and try again.`,
        identityConflict ? "settings" : undefined,
      );
    } finally {
      if (activeSave.current === run) {
        activeSave.current = null;
        setPhase("idle");
        if (identityCommitted && resolvedPigmentIssuer)
          setPigmentIssuer(resolvedPigmentIssuer);
      }
      if (configurableSource) {
        await Promise.all([
          invalidateRemoteMcpSourceViews(queryClient),
          invalidateAllRemoteMcpServerHeaders(queryClient),
        ]);
      }
    }
  };

  const signIn = async () => {
    const run = generation.current;
    if (pending || (configurableSource && !ready(s))) return;
    setFailure(null);
    const slug = server.platformEndpointSlug;
    if (!slug) {
      fail("signin", "This server needs an endpoint before you can sign in.");
      return;
    }
    try {
      const address = new URL(getServerURL());
      const local = ["localhost", "127.0.0.1", "[::1]"].includes(
        address.hostname,
      );
      if (
        address.protocol !== "https:" &&
        !(address.protocol === "http:" && local)
      )
        throw new Error("Insecure address");
    } catch {
      fail(
        "signin",
        `Use an HTTPS server address before signing in to ${name}.`,
      );
      return;
    }
    // A previous verification failure can leave its OAuth tab open.
    cancelPopup();
    setPhase("preparing-signin");
    setFailure(null);
    dispatch({ type: "connection", authorized: false, tested: false });
    const opened = openPopup(
      async () => {
        try {
          if (!status.data?.client) {
            fail(
              "signin",
              `Save your ${name} app credentials first.`,
              "credentials",
            );
            throw new Error("Missing credentials");
          }
          await prepareProviderSource(run, false);
          if (providerKey === "slack") await syncPermissions(requestedScopes);
          if (generation.current !== run)
            throw new Error("Setup target changed");
          const url = firstPartyConnectUrl(`${getServerURL()}/mcp/${slug}`);
          if (!url) throw new Error(`Couldn’t open ${name} sign-in.`);
          setPhase("awaiting-signin");
          return url;
        } catch (err) {
          setPhase("idle");
          if (generation.current === run && status.data?.client)
            fail(
              "signin",
              err instanceof SalesforceInstanceConfigurationError
                ? err.message
                : `Couldn’t start ${name} sign-in. Try again.`,
              err instanceof ConfigurationChanged ||
                err instanceof SalesforceInstanceConfigurationError
                ? "settings"
                : undefined,
            );
          throw err;
        }
      },
      { name: `${providerKey}-setup-signin`, features: "" },
    );
    if (!opened) {
      setPhase("idle");
      fail("signin", `Allow pop-ups to sign in to ${name}.`);
    }
  };

  const test = async () => {
    const run = generation.current;
    if (pending || (configurableSource && !ready(s))) return;
    setPhase("testing");
    setFailure(null);
    setToolCount(null);
    dispatch({ type: "connection", tested: false });
    try {
      const result = await checkConnection();
      if (generation.current !== run) return;
      if (result.status === "ready" && result.toolCount != null) {
        setToolCount(result.toolCount);
        dispatch({ type: "connection", authorized: true, tested: true });
      } else {
        if (result.status === "authorization_required")
          dispatch({ type: "connection", authorized: false, tested: false });
        fail(
          "test",
          connectionFailure(result, "test", name),
          recoveryFor(result),
        );
      }
    } catch (err) {
      if (generation.current === run)
        fail(
          "test",
          err instanceof SalesforceInstanceConfigurationError
            ? err.message
            : `Couldn’t initialize ${name} and list its tools. Check app permissions, sign in again, and retry.`,
          err instanceof SalesforceInstanceConfigurationError
            ? "settings"
            : undefined,
        );
    } finally {
      if (generation.current === run) setPhase("idle");
    }
  };

  const navigate: ProviderConnection["dispatch"] = (action) => {
    if (pending && action.type !== "secret") return;
    if (
      action.type === "complete" &&
      (status.isLoading || status.isError || failure)
    )
      return;
    if (action.type !== "secret") setFailure(null);
    dispatch(action);
  };
  const changeField: ProviderConnection["changeField"] = ({ field, value }) => {
    if (pending) return;
    setFailure(null);
    if (
      providerKey === "slack" &&
      field === "access" &&
      value !== access &&
      status.data?.client &&
      status.data.serverCount > 1
    ) {
      fail(
        "save",
        "This app connection is shared. Update its permissions in Settings.",
        "settings",
      );
      return;
    }
    generation.current++;
    setToolCount(null);
    dispatch({ type: "field", field, value });
    if (
      providerKey === "slack" &&
      field === "access" &&
      value !== access &&
      status.data?.client
    )
      void updatePermissions(scopesFor({ values: { access: value } }));
  };
  const next = async () => {
    if (pending || status.isLoading || status.isError) return;
    setFailure(null);
    if (
      providerKey === "slack" &&
      status.data?.client &&
      !sameScopes(status.data.client.scope, requestedScopes)
    ) {
      if (!(await updatePermissions(requestedScopes))) return;
    }
    if (
      s.step === "credentials" ||
      ((providerKey === "clay" ||
        providerKey === "airtable" ||
        providerKey === "hackerrank" ||
        providerKey === "gc-ai" ||
        providerKey === "omni" ||
        providerKey === "pendo") &&
        s.step === "access") ||
      ((providerKey === "greenhouse" || providerKey === "pigment") &&
        s.step === "client")
    )
      await save();
    else dispatch({ type: "next" });
  };
  return {
    dispatch: navigate,
    next: () => void next(),
    changeField,
    signIn: () => void signIn(),
    testConnection: () => void test(),
    pending,
    error:
      failure?.message ??
      (pigmentDiscoveryFailed
        ? "Couldn’t discover Pigment’s Authorization Server. Try again."
        : status.error
          ? `Couldn’t load saved ${name} credentials. Try again.`
          : null),
    errorStep: failure?.step ?? "save",
    recovery: failure?.recovery,
    retryLoad: () => {
      if (providerKey === "pigment") void discoverPigmentIssuer();
      void status.refetch().catch(() => {});
    },
    cancelSignIn: () => {
      generation.current++;
      cancelPopup();
      // An in-flight scope mutation must settle before another choice can write.
      setPhase(phase === "preparing-signin" ? "saving" : "idle");
      dispatch({ type: "connection", authorized: false, tested: false });
    },
    toolCount,
    loading: status.isLoading || status.isError || pigmentDiscoveryFailed,
    callbackUrl: status.data?.client.callbackUrl,
    savedClientId:
      providerKey === "airtable" && status.data?.client.clientIdMetadataUri
        ? undefined
        : status.data?.client.clientId,
    savedTokenEndpointAuthMethod: status.data?.client.tokenEndpointAuthMethod,
  };
}
