import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { Icon } from "@/components/ui/Icon";
import { Input } from "@/components/ui/Input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Spinner } from "@/components/ui/Spinner";
import { Stack } from "@/components/ui/Stack";
import { Text } from "@/components/ui/Text";
import { useProjectSlugForRequests, useSdkClient } from "@/contexts/Sdk";
import { useProject } from "@/contexts/Auth";
import { useMcpServerAuthenticationReadiness } from "@/hooks/useMcpServerAuthenticationReadiness";
import { supportsAutomaticOAuth } from "@/pages/catalog/hooks/serverMetadata";
import { useRBAC } from "@/hooks/useRBAC";
import {
  invalidateMcpServerQueries,
  mcpServerVisibilityUpdateForm,
} from "@/lib/mcp-server-visibility";
import { useAgentCredentialFields } from "@/lib/authorization-servers";
import { mcpServerRouteParam } from "@/lib/sources";
import { CatalogLogo } from "@/pages/catalog/CatalogLogo";
import type { CatalogServer } from "@/pages/catalog/hooks";
import {
  collectibleHeaders,
  filterToHttpRemotes,
} from "@/pages/catalog/remotes";
import {
  type ServerConfig,
  useRemoteMcpInstallWorkflow,
} from "@/pages/catalog/useRemoteMcpInstallWorkflow";
import { CreationIdentityChoice } from "@/pages/mcp/x/tabs/settings/sections/authentication/CreationIdentityChoice";
import { CredentialsSection } from "@/pages/mcp/x/tabs/settings/sections/authentication/CredentialsSection";
import type { RemoteMcpCreationIdentity } from "@/pages/sources/remote-mcp/configureCreatedIdentity";
import { useRoutes } from "@/routes";
import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import type { ProbeURLResult } from "@gram/client/models/components/probeurlresult.js";
import type { ShadowMCPInventoryServer } from "@gram/client/models/components/shadowmcpinventoryserver.js";
import {
  buildGetMcpServerQuery,
  useGetMcpServer,
} from "@gram/client/react-query/getMcpServer.js";
import { useMcpRegistriesGetServerDetails } from "@gram/client/react-query/mcpRegistriesGetServerDetails.js";
import { useUpdateMcpServerMutation } from "@gram/client/react-query/updateMcpServer.js";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";
import { type Created, CreatedSummary } from "./MakeOfficialSheet";
import {
  shadowMCPCatalogRemote,
  shadowMCPCreatedDescription,
  shadowMCPCreatedTitle,
} from "./shadowMCPOfficialServer";
import { useSaveShadowMCPOfficialServer } from "./useSaveShadowMCPOfficialServer";

type Stage =
  | { kind: "configure" }
  | { kind: "sign-in"; mcpServerId: string; message: string }
  | { kind: "done"; created: Created };

/**
 * Makes a Shadow MCP server official from its Speakeasy catalog entry,
 * without leaving the Shadow MCP page. The catalog version is preferred over
 * a custom server: it carries the entry's name, logo, documentation and the
 * headers it needs. A provider that needs a hand-registered client is set up
 * in the same sheet, with the server's own Identity settings, before the
 * server is turned on and linked.
 */
export function CatalogOfficialSheet({
  server,
  entry,
  probe,
  open,
  onOpenChange,
}: {
  server: ShadowMCPInventoryServer;
  entry: CatalogServer;
  probe: ProbeURLResult | null;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}): JSX.Element {
  const shadowName =
    server.serverName || server.urlHost || server.canonicalServerUrl;
  const gramProject = useProjectSlugForRequests();
  // A catalog listing can leave out an entry's endpoints or strip the
  // headers they need, so the install reads the entry's own details, as the
  // catalog's Add dialog does.
  const details = useMcpRegistriesGetServerDetails(
    {
      registryId: entry.registryId ?? "",
      serverSpecifier: entry.registrySpecifier,
      gramProject,
    },
    undefined,
    {
      enabled: open && !!entry.registryId,
      throwOnError: false,
      staleTime: 0,
      refetchOnWindowFocus: false,
    },
  );
  const detailsLoading = !!entry.registryId && details.isLoading;
  const detailsFailed = !!entry.registryId && details.isError;
  const listedRemotes = entry.registryId
    ? details.data?.remotes
    : entry.remotes;
  const remote = useMemo(
    () =>
      // Only an HTTPS streamable HTTP endpoint can be added from the
      // catalog; any other transport would be created as the wrong kind.
      shadowMCPCatalogRemote(
        filterToHttpRemotes({ ...entry, remotes: listedRemotes }).remotes,
        server.canonicalServerUrl,
      ),
    [entry, listedRemotes, server.canonicalServerUrl],
  );
  const listedButNotServable =
    !remote &&
    !!shadowMCPCatalogRemote(listedRemotes, server.canonicalServerUrl);
  const routes = useRoutes();
  const link = useSaveShadowMCPOfficialServer();
  const project = useProject();
  const { hasScope, isLoading: rbacLoading } = useRBAC();
  const canManageCredentials = hasScope("org:admin");
  const canCreateIdentity =
    !rbacLoading && hasScope("project:write", project.id);
  const agentCredential = useAgentCredentialFields();

  // Prefer catalogue classification when it has provider-specific knowledge.
  // The URL check covers entries whose authentication metadata is unknown.
  const automaticOAuth = supportsAutomaticOAuth(entry);
  const advertisesOAuth =
    automaticOAuth ||
    (probe?.outcome === "authentication_required" &&
      !!probe.protectedResourceMetadataUrl);
  const entryTitle = entry.title || shadowName;

  // Only the endpoint people already use is installed. Both inputs stay
  // stable across renders, or the workflow would start over each time.
  const installServers = useMemo(
    () => (open && remote ? [{ ...entry, remotes: [remote] }] : []),
    [open, entry, remote],
  );
  const initialConfiguration = useMemo(
    () => ({
      name: entryTitle,
      identityMode: (advertisesOAuth
        ? "user"
        : "none") as RemoteMcpCreationIdentity,
    }),
    [entryTitle, advertisesOAuth],
  );
  const workflow = useRemoteMcpInstallWorkflow({
    servers: installServers,
    initialConfiguration,
    autoSelectRemotes: true,
  });

  const [stage, setStage] = useState<Stage>({ kind: "configure" });
  const [error, setError] = useState<string | null>(null);
  const [working, setWorking] = useState(false);
  // Set when this opening starts an install, and cleared once its result is
  // handled. The workflow keeps its complete phase across a close, so a
  // reopened sheet must not act on the previous install's result.
  const started = useRef(false);
  // What the admin entered for the last attempt, put back after a failed
  // install starts the workflow over.
  const attempted = useRef<ServerConfig | null>(null);
  const restore = useRef<ServerConfig | null>(null);

  const resetWorkflow = workflow.reset;
  useEffect(() => {
    if (!open) return;
    setStage({ kind: "configure" });
    setError(null);
    started.current = false;
    resetWorkflow();
    // Each opening starts over; the workflow's reset is stable per opening.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const config =
    workflow.phase === "configure" ? workflow.serverConfigs[0] : undefined;
  const updateConfig =
    workflow.phase === "configure" ? workflow.updateServerConfig : undefined;
  const setHeaderValue =
    workflow.phase === "configure" ? workflow.setHeaderValue : undefined;
  const agentValue = agentCredential.authorizationValue;
  const configAgent = config?.agentAuthorization;
  // Follow the credential the admin types, and apply it again whenever the
  // workflow starts over (a reopened sheet or a retry), since the field
  // keeps its value across both.
  useEffect(() => {
    if (!updateConfig || configAgent === undefined) return;
    if (configAgent === agentValue) return;
    updateConfig(0, { agentAuthorization: agentValue });
  }, [agentValue, configAgent, updateConfig]);

  // After a failed install the workflow starts over; put back what the
  // admin entered so they can fix it and try again.
  useEffect(() => {
    const saved = restore.current;
    if (!saved || !updateConfig || !setHeaderValue) return;
    restore.current = null;
    updateConfig(0, { name: saved.name, identityMode: saved.identityMode });
    if (!remote) return;
    for (const header of collectibleHeaders(remote)) {
      const value =
        saved.headerValues[`${remote.url} ${header.name.toLowerCase()}`];
      if (value) setHeaderValue(0, remote.url, header.name, value);
    }
  }, [updateConfig, setHeaderValue, remote]);

  const finish = async (
    mcpServerId: string,
    slug: string | undefined,
    name: string,
  ) => {
    let linkFailed = false;
    try {
      await link.save({
        serverUrl: server.canonicalServerUrl,
        mcpServerId,
      });
    } catch {
      linkFailed = true;
    }
    const routeParam = mcpServerRouteParam({ id: mcpServerId, slug });
    setStage({
      kind: "done",
      created: {
        name,
        serverHref: routes.mcp.details.overview.href(routeParam),
        settingsHref: routes.mcp.details.settings.href(routeParam),
        setupRequired: null,
        linkFailed,
      },
    });
  };

  // The install reports its result as a phase; act on it once, and only for
  // an install this opening started.
  const finishRef = useRef(finish);
  finishRef.current = finish;
  useEffect(() => {
    if (workflow.phase !== "complete" || !started.current) return;
    started.current = false;
    const status = workflow.statuses[0];
    if (!status?.mcpServerId) {
      setError(status?.error ?? "The server could not be added.");
      setStage({ kind: "configure" });
      setWorking(false);
      // Nothing was added, but the workflow ends in its complete phase.
      // Start it over so the form can be edited and sent again.
      restore.current = attempted.current;
      resetWorkflow();
      return;
    }
    if (status.setupRequired) {
      setStage({
        kind: "sign-in",
        mcpServerId: status.mcpServerId,
        message: status.setupRequired,
      });
      setWorking(false);
      return;
    }
    void finishRef
      .current(status.mcpServerId, status.mcpServerParam, status.name)
      .finally(() => setWorking(false));
  }, [workflow, resetWorkflow]);

  const add = async () => {
    if (workflow.phase !== "configure" || !workflow.canInstall) return;
    attempted.current = config ?? null;
    setError(null);
    setWorking(true);
    started.current = true;
    try {
      await workflow.startInstall();
    } catch (err) {
      started.current = false;
      setError(
        err instanceof Error ? err.message : "The server could not be added.",
      );
      setWorking(false);
    }
  };

  const busy = working || workflow.phase === "installing";
  const headers = remote ? collectibleHeaders(remote) : [];
  const missingHeader = headers.some(
    (header) =>
      header.isRequired &&
      !(
        config?.headerValues[`${remote?.url} ${header.name.toLowerCase()}`] ??
        ""
      ).trim(),
  );
  const identityMode = config?.identityMode ?? "none";
  const identitySummary =
    identityMode === "user"
      ? advertisesOAuth && !automaticOAuth
        ? "Each person signs in as themselves. Its provider needs a client you register, which you enter next."
        : "Each person signs in as themselves."
      : identityMode === "agent"
        ? "Every caller uses one shared credential."
        : "Speakeasy adds no sign-in.";

  return (
    <Sheet
      open={open}
      onOpenChange={(next) => {
        // Closing mid-install would hide whether the server was made.
        if (busy) return;
        onOpenChange(next);
      }}
    >
      <SheetContent
        side="right"
        className="flex w-[680px] max-w-[calc(100vw-2rem)] flex-col sm:max-w-[680px]"
      >
        <SheetHeader className="px-6 pt-6 pb-0">
          <SheetTitle className="text-lg font-semibold">
            {stage.kind === "done"
              ? shadowMCPCreatedTitle(stage.created)
              : stage.kind === "sign-in"
                ? "Set up sign-in"
                : "Add from the catalog"}
          </SheetTitle>
          <SheetDescription>
            {stage.kind === "done"
              ? shadowMCPCreatedDescription(stage.created, shadowName)
              : stage.kind === "sign-in"
                ? rbacLoading
                  ? "Checking who can finish sign-in setup."
                  : canManageCredentials
                    ? `${entryTitle} is added but stays off until people can sign in. Add a credential, then turn the server on.`
                    : `${entryTitle} is added but needs an organization admin to add its credential.`
                : `Speakeasy adds the catalog version of ${entryTitle} and makes it the official version of ${shadowName}.`}
          </SheetDescription>
        </SheetHeader>

        <div className="flex-1 space-y-6 overflow-y-auto px-6 py-6">
          {stage.kind === "done" ? (
            <CreatedSummary created={stage.created} shadowName={shadowName} />
          ) : null}

          {stage.kind === "sign-in" ? (
            <Stack gap={4}>
              <Alert variant="warning" dismissible={false}>
                {stage.message}
              </Alert>
              {!rbacLoading && !canManageCredentials && (
                <Alert variant="warning" dismissible={false}>
                  Ask an organization admin to open this server’s Settings and
                  finish setup under Sign-in.
                </Alert>
              )}
              <SignInSetup mcpServerId={stage.mcpServerId} />
            </Stack>
          ) : null}

          {stage.kind === "configure" ? (
            <Stack gap={5}>
              <div className="border-border flex items-center gap-3 border p-3">
                <CatalogLogo server={entry} className="size-9" />
                <div className="min-w-0">
                  <Text variant="small" className="truncate font-medium">
                    {entryTitle}
                  </Text>
                  <Text muted small className="truncate font-mono text-xs">
                    {entry.registrySpecifier}
                  </Text>
                </div>
              </div>
              {detailsLoading ? (
                <div className="text-muted-foreground flex items-center gap-2 text-sm">
                  <Spinner className="size-4" />
                  Loading the catalog entry
                </div>
              ) : null}
              {detailsFailed ? (
                <Alert variant="error" dismissible={false}>
                  The catalog entry could not be loaded. Close this sheet and
                  try again.
                </Alert>
              ) : null}
              {!detailsLoading && !detailsFailed && !remote ? (
                <Alert variant="error" dismissible={false}>
                  {listedButNotServable
                    ? "The catalog lists this URL only over a connection Speakeasy cannot add from the catalog. Make a new server with this URL instead, under Advanced."
                    : "The catalog entry no longer lists this URL."}
                </Alert>
              ) : null}
              <Stack gap={1}>
                <label
                  htmlFor="catalog-official-name"
                  className="text-sm leading-none font-medium"
                >
                  Name
                </label>
                <Input
                  id="catalog-official-name"
                  value={config?.name ?? entryTitle}
                  onChange={(name) => updateConfig?.(0, { name })}
                  disabled={busy}
                />
              </Stack>
              {headers.map((header) => (
                <Stack gap={1} key={header.name}>
                  <label
                    htmlFor={`catalog-header-${header.name}`}
                    className="text-sm leading-none font-medium"
                  >
                    {header.name}
                    {header.isRequired ? "" : " (optional)"}
                  </label>
                  <Input
                    id={`catalog-header-${header.name}`}
                    type={header.isSecret ? "password" : "text"}
                    placeholder={header.placeholder}
                    value={
                      config?.headerValues[
                        `${remote?.url} ${header.name.toLowerCase()}`
                      ] ?? ""
                    }
                    onChange={(value) =>
                      workflow.phase === "configure" && remote
                        ? workflow.setHeaderValue(
                            0,
                            remote.url,
                            header.name,
                            value,
                          )
                        : undefined
                    }
                    disabled={busy}
                  />
                  {header.description ? (
                    <Text muted small>
                      {header.description}
                    </Text>
                  ) : null}
                </Stack>
              ))}
              <Stack gap={1}>
                <Text variant="small" className="font-medium">
                  Sign-in
                </Text>
                <Text muted small>
                  {identitySummary}
                </Text>
              </Stack>

              <Collapsible className="border-border border-t pt-4">
                <CollapsibleTrigger className="text-muted-foreground hover:text-foreground flex items-center gap-1 text-sm transition-colors [&[data-state=open]>svg]:rotate-90">
                  <Icon name="chevron-right" className="size-3.5" aria-hidden />
                  Details
                </CollapsibleTrigger>
                <CollapsibleContent className="mt-4 space-y-5">
                  <CreationIdentityChoice
                    value={identityMode}
                    onChange={(next) =>
                      updateConfig?.(0, { identityMode: next })
                    }
                    credential={agentCredential}
                    upstreamName={config?.name.trim() || entryTitle}
                    advertisesOAuth={advertisesOAuth}
                    authenticationRequired={
                      probe?.outcome === "authentication_required"
                    }
                    canCreateIdentity={canCreateIdentity}
                    rbacLoading={rbacLoading}
                  />
                </CollapsibleContent>
              </Collapsible>

              {workflow.phase === "configure" &&
              workflow.installBlockedReason ? (
                <Alert variant="error" dismissible={false}>
                  {workflow.installBlockedReason}
                </Alert>
              ) : null}
              {error ? (
                <Alert variant="error" dismissible={false}>
                  {error}
                </Alert>
              ) : null}
            </Stack>
          ) : null}
        </div>

        <SheetFooter className="flex-row items-center justify-end gap-2 border-t px-6 py-4">
          {stage.kind === "done" ? (
            <Button variant="primary" onClick={() => onOpenChange(false)}>
              <Button.Text>Done</Button.Text>
            </Button>
          ) : null}
          {stage.kind === "sign-in" ? (
            <TurnOnAndLink
              mcpServerId={stage.mcpServerId}
              canManageCredentials={!rbacLoading && canManageCredentials}
              onLinked={(mcpServer) =>
                void finish(
                  mcpServer.id,
                  mcpServer.slug,
                  mcpServer.name || entryTitle,
                )
              }
            />
          ) : null}
          {stage.kind === "configure" ? (
            <>
              <Button
                variant="secondary"
                disabled={busy}
                onClick={() => onOpenChange(false)}
              >
                <Button.Text>Cancel</Button.Text>
              </Button>
              <Button
                variant="primary"
                disabled={
                  busy ||
                  !remote ||
                  workflow.phase !== "configure" ||
                  !workflow.canInstall ||
                  missingHeader ||
                  (identityMode === "user" && !canCreateIdentity) ||
                  (identityMode === "agent" && agentValue.trim() === "")
                }
                onClick={() => void add()}
              >
                {busy ? (
                  <Button.LeftIcon>
                    <Spinner className="mr-0 size-4" />
                  </Button.LeftIcon>
                ) : null}
                <Button.Text>
                  {busy ? "Adding" : "Add and make official"}
                </Button.Text>
              </Button>
            </>
          ) : null}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}

/** The new server's own Identity settings, inside the sheet. */
function SignInSetup({ mcpServerId }: { mcpServerId: string }) {
  const serverQuery = useGetMcpServer({ id: mcpServerId }, undefined, {
    throwOnError: false,
  });
  if (serverQuery.isError) {
    return (
      <div className="flex items-center gap-2">
        <Text small>The server could not be loaded.</Text>
        <Button
          variant="secondary"
          size="sm"
          onClick={() => void serverQuery.refetch()}
        >
          <Button.Text>Retry</Button.Text>
        </Button>
      </div>
    );
  }
  if (!serverQuery.data) {
    return (
      <div className="text-muted-foreground flex items-center gap-2 text-sm">
        <Spinner className="size-4" />
        Loading the server
      </div>
    );
  }
  return <CredentialsSection mcpServer={serverQuery.data} />;
}

/**
 * Turns the new server on, then links it. A server people cannot sign in to
 * would fail every call, so an admin sets up an outbound credential first.
 */
function TurnOnAndLink({
  mcpServerId,
  canManageCredentials,
  onLinked,
}: {
  mcpServerId: string;
  canManageCredentials: boolean;
  onLinked: (mcpServer: McpServer) => void;
}) {
  const client = useSdkClient();
  const queryClient = useQueryClient();
  const update = useUpdateMcpServerMutation({ onError: () => {} });
  const [pending, setPending] = useState(false);
  const [failed, setFailed] = useState<string | null>(null);
  // A failed check is unknown, not a definitive open setup step.
  const serverQuery = useGetMcpServer({ id: mcpServerId }, undefined, {
    throwOnError: false,
  });
  const readiness = useMcpServerAuthenticationReadiness(serverQuery.data);
  const checking = serverQuery.isLoading || readiness.loading;
  const unavailable = serverQuery.isError || readiness.unavailable;
  const signInOpen = !unavailable && !readiness.ready;

  const turnOn = async () => {
    setPending(true);
    setFailed(null);
    try {
      const latest = await queryClient.fetchQuery({
        ...buildGetMcpServerQuery(client, { id: mcpServerId }),
        staleTime: 0,
      });
      const updated =
        latest.visibility === "disabled"
          ? await update.mutateAsync({
              request: {
                updateMcpServerForm: mcpServerVisibilityUpdateForm(
                  latest,
                  "private",
                ),
              },
            })
          : latest;
      await invalidateMcpServerQueries(queryClient);
      onLinked(updated);
    } catch (err) {
      setFailed(
        err instanceof Error
          ? err.message
          : "The server could not be turned on.",
      );
    } finally {
      setPending(false);
    }
  };

  return (
    <div className="flex w-full items-center justify-between gap-3">
      <Text muted small className={failed ? "text-destructive" : undefined}>
        {failed ??
          (unavailable
            ? "Could not verify sign-in to the resource behind this server."
            : signInOpen && !checking && canManageCredentials
              ? "Add or turn on a credential above to enable this server."
              : "")}
      </Text>
      <Button
        variant="primary"
        disabled={pending || checking || signInOpen}
        onClick={() => void turnOn()}
      >
        {pending ? (
          <Button.LeftIcon>
            <Spinner className="mr-0 size-4" />
          </Button.LeftIcon>
        ) : null}
        <Button.Text>
          {pending ? "Turning on" : "Turn on and make official"}
        </Button.Text>
      </Button>
    </div>
  );
}
