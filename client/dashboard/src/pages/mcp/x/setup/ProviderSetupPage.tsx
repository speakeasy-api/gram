import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import {
  parsePolicyNewPrefill,
  policyNewPrefillQuery,
} from "@/pages/security/policy-new-prefill";
import { useSdkClient } from "@/contexts/Sdk";
import { useQueryClient } from "@tanstack/react-query";
import { invalidateAllMetaMcpMembers } from "@gram/client/react-query/metaMcpMembers";
import { oktaSelectionForUrl } from "@/pages/catalog/provider-setup/okta";
import { bambooHRSelectionForUrl } from "@/pages/catalog/provider-setup/bamboohr";
import { netSuiteSelectionForUrl } from "@/pages/catalog/provider-setup/netsuite";
import { pendoSelectionForUrl } from "@/pages/catalog/provider-setup/pendo";
import { pigmentSelectionForUrl } from "@/pages/catalog/provider-setup/pigment";
import { Button } from "@/components/ui/Button";
import { Alert } from "@/components/ui/Alert";
import { SetupBody } from "@/pages/catalog/provider-setup/SetupBody";
import { useRemoteMcpServerHeaders } from "@gram/client/react-query/remoteMcpServerHeaders";
import { snowflakeSelectionForUrl } from "@/pages/catalog/provider-setup/snowflake";
import {
  salesforceSelectionForUrl,
  salesforceInstanceConfiguration,
} from "@/pages/catalog/provider-setup/salesforce";
import type { State } from "@/pages/catalog/provider-setup/state";
import { useEffect, useReducer, useState } from "react";
import { toast } from "sonner";
import { invalidateMcpServerQueries } from "@/lib/mcp-server-visibility";
import { useProviderConnection } from "./useProviderConnection";
import { Link, Navigate, useNavigate, useSearchParams } from "react-router";
import { useOrganization, useProject, useSession } from "@/contexts/Auth";
import { Skeleton } from "@/components/ui/Skeleton";
import { useRoutes } from "@/routes";
import { mcpServerRouteParam } from "@/lib/sources";
import { SETTINGS_GROUPS } from "@/components/detail/settings-groups";
import type { McpServer } from "@gram/client/models/components/mcpserver";
import { useGetRemoteMcpServer } from "@gram/client/react-query/getRemoteMcpServer";
import { SetupContext } from "@/pages/catalog/provider-setup/setup-context";
import { names, reduce, steps } from "@/pages/catalog/provider-setup/state";
import { GuideSetupPage } from "./GuideSetupPage";
import {
  type SetupProvider,
  providerProgressKey,
  setupProviderFor,
  loadProviderProgress,
  saveProviderProgress,
  providerSourceFingerprint,
} from "./provider-setup";

const GATEWAY_HANDOFF_PROVIDERS = new Set<SetupProvider>([
  "snowflake",
  "okta",
  "bamboohr",
  "netsuite",
  "pigment",
  "thoughtspot",
]);

function supportsGatewayHandoff(provider: SetupProvider): boolean {
  return GATEWAY_HANDOFF_PROVIDERS.has(provider);
}

export function ProviderSetupPage({
  mcpServer,
}: {
  mcpServer: McpServer;
}): JSX.Element {
  const routes = useRoutes();
  const isSupportSession = useIsSupportSession();
  const remoteId = mcpServer.remoteMcpServerId ?? "";
  const remote = useGetRemoteMcpServer({ id: remoteId }, undefined, {
    enabled: !!remoteId,
    throwOnError: false,
  });
  const overview = routes.mcp.details.overview.href(
    mcpServerRouteParam(mcpServer),
  );
  if (!remoteId) return <Navigate to={overview} replace />;
  if (remote.isLoading) return <Skeleton className="h-64 w-full" />;
  if (remote.isError)
    return (
      <Alert variant="error">
        Couldn’t load this server’s setup.{" "}
        <Button variant="secondary" onClick={() => void remote.refetch()}>
          <Button.Text>Retry</Button.Text>
        </Button>
      </Alert>
    );
  const provider = setupProviderFor(remote.data);
  // Providers without a guided flow get their written guide, full page.
  if (!provider)
    return (
      <GuideSetupPage
        serverUrl={remote.data?.url}
        mcpServer={mcpServer}
        overviewHref={overview}
      />
    );
  if (isSupportSession)
    return (
      <Alert variant="warning" dismissible={false}>
        Guided setup is unavailable during a support session.
      </Alert>
    );
  if (provider === "okta")
    return (
      <ProviderSetupFlow
        provider="okta"
        serverUrl={remote.data?.url ?? ""}
        mcpServer={mcpServer}
        overviewHref={overview}
        initialValues={oktaSelectionForUrl(remote.data?.url) ?? undefined}
      />
    );
  if (provider === "snowflake")
    return (
      <ProviderSetupFlow
        provider="snowflake"
        serverUrl={remote.data?.url ?? ""}
        mcpServer={mcpServer}
        overviewHref={overview}
        initialValues={snowflakeSelectionForUrl(remote.data?.url) ?? undefined}
      />
    );
  if (provider === "netsuite")
    return (
      <ProviderSetupFlow
        provider="netsuite"
        mcpServer={mcpServer}
        serverUrl={remote.data?.url ?? ""}
        overviewHref={overview}
        initialValues={netSuiteSelectionForUrl(remote.data?.url) ?? undefined}
      />
    );
  if (provider === "bamboohr")
    return (
      <ProviderSetupFlow
        provider="bamboohr"
        serverUrl={remote.data?.url ?? ""}
        mcpServer={mcpServer}
        overviewHref={overview}
        initialValues={bambooHRSelectionForUrl(remote.data?.url) ?? undefined}
      />
    );
  if (provider === "pendo")
    return (
      <ProviderSetupFlow
        provider="pendo"
        serverUrl={remote.data?.url ?? ""}
        mcpServer={mcpServer}
        overviewHref={overview}
        initialValues={pendoSelectionForUrl(remote.data?.url) ?? undefined}
      />
    );
  if (provider === "pigment")
    return (
      <ProviderSetupFlow
        provider="pigment"
        serverUrl={remote.data?.url ?? ""}
        mcpServer={mcpServer}
        overviewHref={overview}
        initialValues={pigmentSelectionForUrl(remote.data?.url) ?? undefined}
      />
    );
  if (provider === "salesforce")
    return (
      <SalesforceSetupEntry
        serverUrl={remote.data?.url ?? ""}
        mcpServer={mcpServer}
        overviewHref={overview}
      />
    );
  return (
    <ProviderSetupFlow
      provider={provider}
      serverUrl={remote.data?.url ?? ""}
      mcpServer={mcpServer}
      overviewHref={overview}
    />
  );
}
function SalesforceSetupEntry({
  serverUrl,
  mcpServer,
  overviewHref,
}: {
  serverUrl: string;
  mcpServer: McpServer;
  overviewHref: string;
}): JSX.Element {
  const routes = useRoutes();
  const headers = useRemoteMcpServerHeaders(
    { remoteMcpServerId: mcpServer.remoteMcpServerId! },
    undefined,
    { throwOnError: false },
  );
  if (headers.isPending) return <Skeleton className="h-64 w-full" />;
  if (headers.isError)
    return (
      <Alert variant="error">
        Couldn’t load Salesforce connection configuration.{" "}
        <Button variant="secondary" onClick={() => void headers.refetch()}>
          <Button.Text>Retry</Button.Text>
        </Button>
      </Alert>
    );
  let instanceUrl;
  try {
    instanceUrl = salesforceInstanceConfiguration(
      headers.data.headers,
    ).instanceUrl;
  } catch (error) {
    return (
      <Alert variant="error">
        {error instanceof Error
          ? error.message
          : "Review the MCP-Instance-URL header in identity settings."}{" "}
        <Link
          to={
            routes.mcp.details.settings.href(mcpServerRouteParam(mcpServer)) +
            "#authentication"
          }
        >
          Open identity settings
        </Link>
      </Alert>
    );
  }
  return (
    <ProviderSetupFlow
      provider="salesforce"
      serverUrl={serverUrl}
      mcpServer={mcpServer}
      overviewHref={overviewHref}
      initialValues={{ ...salesforceSelectionForUrl(serverUrl), instanceUrl }}
      sourceInstance={instanceUrl}
    />
  );
}
function ProviderSetupFlow({
  provider,
  serverUrl,
  mcpServer,
  overviewHref,
  initialValues,
  sourceInstance,
}: {
  initialValues?: Partial<State["values"]>;
  sourceInstance?: string;
  provider: SetupProvider;
  serverUrl: string;
  mcpServer: McpServer;
  overviewHref: string;
}): JSX.Element {
  const organization = useOrganization(),
    project = useProject(),
    session = useSession();
  const storageKey = providerProgressKey(
    provider,
    session.user.id,
    organization.id,
    project.id,
    mcpServer.id,
  );
  return (
    <RetainedProviderSetup
      provider={provider}
      serverUrl={serverUrl}
      serverName={mcpServer.name ?? mcpServer.slug ?? names[provider]}
      key={storageKey}
      initialValues={initialValues}
      sourceInstance={sourceInstance}
      storageKey={storageKey}
      overviewHref={overviewHref}
      mcpServer={mcpServer}
    />
  );
}
function RetainedProviderSetup({
  provider,
  serverUrl,
  serverName,
  storageKey,
  overviewHref,
  mcpServer,
  initialValues,
  sourceInstance,
}: {
  initialValues?: Partial<State["values"]>;
  sourceInstance?: string;
  mcpServer: McpServer;
  provider: SetupProvider;
  serverUrl: string;
  serverName: string;
  storageKey: string;
  overviewHref: string;
}): JSX.Element {
  const navigate = useNavigate();
  const routes = useRoutes();
  const [params] = useSearchParams();
  const gatewayId = supportsGatewayHandoff(provider)
    ? params.get("attachToGateway")
    : null;
  const completionHref =
    supportsGatewayHandoff(provider) && params.get("customizePolicy") === "true"
      ? routes.policyCenter.new.href() +
        policyNewPrefillQuery({
          ...parsePolicyNewPrefill(params),
          mcpServerIds: [mcpServer.id],
        })
      : gatewayId
        ? routes.mcp.gateway.overview.href(gatewayId)
        : overviewHref;
  const [s, dispatch] = useReducer(reduce, storageKey, (key) => {
    const progress = loadProviderProgress(
      provider,
      key,
      initialValues,
      provider === "salesforce" ||
        provider === "snowflake" ||
        provider === "okta" ||
        provider === "bamboohr" ||
        provider === "netsuite" ||
        provider === "pendo" ||
        provider === "pigment"
        ? providerSourceFingerprint(mcpServer.remoteMcpServerId, {
            url: serverUrl,
            instanceUrl: sourceInstance,
          })
        : undefined,
    );
    // A completed setup reopens on its connection check, not the plan. A
    // saved path without one keeps its own step.
    const ids = steps(progress).map((step) => step.id);
    if (!mcpServer.setupGuideCompletedAt || !ids.includes("test"))
      return progress;
    if (provider === "pigment") {
      if (!pigmentSelectionForUrl(progress.values.pigmentWorkspaceUrl))
        return { ...progress, step: "workspace" };
      if (progress.values.pigmentCallbackAllowed !== "confirmed")
        return { ...progress, step: "client" };
    }
    return {
      ...progress,
      step: "test",
      done: ids.filter((id) => id !== "test"),
    };
  });
  useEffect(() => {
    saveProviderProgress(storageKey, s);
    if (s.screen === "success") void navigate(completionHref);
  }, [storageKey, s, completionHref, navigate]);
  // Each step starts at the top of the Setup page. The page body is bound
  // too, so target the detail frame's scroller nested inside it.
  useEffect(() => {
    document
      .querySelector("[data-page-bound] [data-page-bound]")
      ?.scrollTo?.(0, 0);
  }, [s.step, s.screen]);
  if (s.screen === "success") return <></>;
  return (
    <LiveSetupConnection
      s={s}
      dispatch={dispatch}
      mcpServer={mcpServer}
      serverUrl={serverUrl}
      sourceInstance={sourceInstance}
      serverName={serverName}
    />
  );
}
function LiveSetupConnection({
  sourceInstance,
  s,
  dispatch,
  mcpServer,
  serverUrl,
  serverName,
}: {
  sourceInstance?: string;
  s: Parameters<typeof useProviderConnection>[0];
  dispatch: Parameters<typeof useProviderConnection>[1];
  mcpServer: McpServer;
  serverUrl: string;
  serverName: string;
}): JSX.Element {
  const sdk = useSdkClient();
  const cache = useQueryClient();
  const [params] = useSearchParams();
  const gatewayId = supportsGatewayHandoff(s.provider)
    ? params.get("attachToGateway")
    : null;
  const live = useProviderConnection(
    s,
    dispatch,
    mcpServer,
    {
      url: serverUrl,
      instanceUrl: sourceInstance,
    },
    gatewayId
      ? async () => {
          const { members } = await sdk.metaMcp.listMembers({
            metaMcpServerId: gatewayId,
          });
          if (!members.some((member) => member.mcpServerId === mcpServer.id))
            await sdk.metaMcp.addMember({
              addMetaMcpMemberForm: {
                metaMcpServerId: gatewayId,
                mcpServerId: mcpServer.id,
              },
            });
          await invalidateAllMetaMcpMembers(cache);
        }
      : undefined,
  );
  const routes = useRoutes();
  const settingsBaseHref = routes.mcp.details.settings.href(
    mcpServerRouteParam(mcpServer),
  );
  const settingsHref = `${settingsBaseHref}#${SETTINGS_GROUPS.identity.id}`;
  const availabilityHref = `${settingsBaseHref}#${SETTINGS_GROUPS.general.id}`;
  const [completing, setCompleting] = useState(false);
  // Record completion before leaving so a reopened Setup starts at its
  // connection check; a failed write keeps the user here to retry.
  const complete = async () => {
    setCompleting(true);
    try {
      await sdk.mcpServers.setSetupGuideCompleted({
        setSetupGuideCompletedRequestBody: {
          id: mcpServer.id,
          completed: true,
        },
      });
    } catch {
      toast.error("Unable to save setup status. Try again.");
      setCompleting(false);
      return;
    }
    // Overview reads the done mark, so refresh it before going there. The
    // mark is saved; a failed refresh only leaves the cache stale.
    await invalidateMcpServerQueries(cache).catch(() => {});
    dispatch({ type: "complete" });
  };
  return (
    <SetupContext
      value={{
        s,
        dispatch: live.dispatch,
        live: {
          ...live,
          settingsHref,
          availabilityHref,
          complete: () => void complete(),
          completing,
        },
      }}
    >
      <SetupBody serverUrl={serverUrl} serverName={serverName} />
    </SetupContext>
  );
}
