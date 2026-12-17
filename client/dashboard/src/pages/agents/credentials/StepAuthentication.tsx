import { useRoutes } from "@/routes";
import { mcpServerRouteParam } from "@/lib/sources";
import { ServerAddresses } from "./ServerAddresses";
import { ServerInfoPopover } from "./ServerInfoPopover";
import { useServerAddresses } from "./useServerAddresses";
import { useEffect, useRef, useState, type JSX, type ReactNode } from "react";
import type { RemoteSession } from "@gram/client/models/components/remotesession.js";
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/Accordion";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Text } from "@/components/ui/Text";
import { IdentityAvatar } from "@/components/identity-avatar";
import { useSession } from "@/contexts/Auth";
import {
  connectionLifetime,
  connectionLifetimeLabel,
} from "@/components/sessions/connection-lifetime";
import { useOAuthPopup } from "@/components/sessions/useOAuthPopup";
import { AlertTriangle, Check, LockKeyhole, RefreshCw, X } from "lucide-react";
import { toast } from "sonner";
import { cn } from "@/lib/utils";
import {
  assignableOwnConnection,
  othersAttachedConnection,
  replaceableConnection,
  displayedConnections,
  missingSignInsSentence,
  refreshOutcome,
  serversNeedingConnection,
} from "./connectionAttention";
import { KeyCredentialChoice } from "./KeyCredentialChoice";
import { ACCOUNT_CHOICE } from "./keyCredentialChoices";
import { SignInPath } from "./SignInPath";
import { WizardStepHeader } from "./WizardChrome";
import type { OwnerConnections } from "./useOwnerConnections";
import type { InventoryServer } from "./useServerInventory";

function IdentityRepairLink({ server }: { server: InventoryServer }) {
  const routes = useRoutes({ projectSlug: server.projectSlug });
  const href = routes.mcp.details.settings.href(mcpServerRouteParam(server));
  return (
    <a
      className="underline"
      href={`${href}#authentication`}
      target="_blank"
      rel="noreferrer"
    >
      Open Sign-in settings
    </a>
  );
}

const NO_SERVERS: string[] = [];

/** A sign-in opened from a row, and the connection it is meant to replace. */
interface SignInAttempt {
  server: string;
  replaces?: RemoteSession;
}

export function StepAuthentication({
  servers,
  connections,
  allServers,
  onRemove,
  onConnected,
  onAssign,
  onReplace,
  assigning,
  listAction,
  credentialChoice,
  showHeader = true,
  addressesForAgent,
}: {
  servers: InventoryServer[];
  connections: OwnerConnections;
  allServers: boolean;
  onRemove: (id: string) => void;
  /**
   * Called with the server once the reader's own connection to it, just
   * signed in to, is ready, for a page that assigns it as it is made.
   * `replaces` names the other member's connection the row showed when the
   * reader chose to connect their own account in its place.
   */
  onConnected?: (serverId: string, replaces?: string) => void;
  /**
   * Gives an existing agent the reader's own working connection to a server
   * it has none for. Only offered where this is set: nothing assigns the
   * reader's connection to an agent unless they ask.
   */
  onAssign?: (serverId: string) => void;
  /**
   * Gives an existing agent the reader's own working connection to a server
   * in place of another member's working one. Only offered where this is set,
   * and only on the reader's click.
   */
  onReplace?: (serverId: string, replaces: string) => void;
  /** The servers whose assignment is being saved. */
  assigning?: ReadonlySet<string>;
  /** Shown at the top right of the server list. */
  listAction?: ReactNode;
  /**
   * How the agent's keys sign in to a server that offers shared credentials,
   * asked on the server's own row: the sign-in is this step's question, not
   * the picker's. `show` says which rows ask.
   */
  credentialChoice?: {
    show: (serverId: string) => boolean;
    value: (serverId: string) => string | undefined;
    onChange: (serverId: string, authClientId: string) => void;
  };
  /** False where the page around it already titles the step. */
  showHeader?: boolean;
  /**
   * The agent whose addresses are shown under each server: where it can call
   * the server, as the runtime answers. Set for an agent that exists; during
   * setup the install step gives the address.
   */
  addressesForAgent?: string;
}): JSX.Element {
  // One read for the whole list. A server it leaves out, or any server while
  // it is out or has failed, shows no address. Every row is asked about, a
  // toolset the server list has no record for too: the toolset's own server
  // may serve it even though the list has not caught up.
  const addresses = useServerAddresses(
    addressesForAgent,
    addressesForAgent ? servers.map((server) => server.id) : NO_SERVERS,
  );
  const { user } = useSession();
  // The server whose sign-in popup is open, and then the one whose connection
  // is being read back after it closed. `replaces` is the other member's
  // connection the row showed when the reader chose to connect their own
  // account in its place.
  const connecting = useRef<SignInAttempt | null>(null);
  const [reading, setReading] = useState<SignInAttempt | null>(null);
  const oauth = useOAuthPopup(async (reason) => {
    // Taken before the refetch: another sign-in opened while it runs must
    // not replace the server this one was for.
    const attempt = reason === "popup-closed" ? connecting.current : null;
    if (attempt !== null) connecting.current = null;
    await connections.refetch();
    if (attempt !== null) setReading(attempt);
  });
  // Only a connection that is now usable is worth saving: closing the popup
  // without signing in changes nothing. A replacement also needs the reader's
  // own working session for the sign-in the other member's connection uses,
  // since the server reads as ready on that connection alone.
  const readStatus =
    reading === null
      ? undefined
      : connections.byServer.get(reading.server)?.status;
  const ownForReplacement =
    reading?.replaces !== undefined &&
    (connections.ownByServer?.get(reading.server) ?? []).some(
      (own) =>
        own.remoteSessionClientId === reading.replaces?.remoteSessionClientId,
    );
  useEffect(() => {
    if (reading === null || readStatus === "checking") return;
    setReading(null);
    if (readStatus !== "ready") return;
    if (!reading.replaces) onConnected?.(reading.server);
    else if (ownForReplacement)
      onConnected?.(reading.server, reading.replaces.id);
  }, [reading, readStatus, ownForReplacement, onConnected]);
  const [openRows, setOpenRows] = useState<string[]>([]);
  // Editing shows only the existing agent assignment; an available personal
  // connection is a candidate until the editor chooses to assign it.
  const displayed = displayedConnections(connections);
  // The server whose connection status is being refreshed, and then the one
  // whose refreshed status is told once it is read. One refresh re-reads
  // every row, so only one runs at a time.
  const [refreshing, setRefreshing] = useState<string | null>(null);
  const [refreshed, setRefreshed] = useState<string | null>(null);
  const refreshedConnection =
    refreshed === null ? undefined : displayed.get(refreshed);
  const refreshedName = servers.find((server) => server.id === refreshed)?.name;
  useEffect(() => {
    if (refreshed === null) return;
    if (!refreshedConnection || refreshedConnection.status === "checking")
      return;
    setRefreshed(null);
    const { tone, message } = refreshOutcome(
      refreshedName ?? "this server",
      refreshedConnection,
    );
    toast[tone](message);
  }, [refreshed, refreshedConnection, refreshedName]);
  const refresh = async (serverId: string, serverName: string) => {
    setRefreshing(serverId);
    try {
      await connections.refetch();
    } catch {
      toast.error(
        `Could not check the connection to ${serverName}. Try again.`,
      );
      return;
    } finally {
      setRefreshing(null);
    }
    setRefreshed(serverId);
  };
  const missing = serversNeedingConnection(servers, displayed);
  return (
    <div className="space-y-5">
      {showHeader && (
        <WizardStepHeader
          title="MCP sign-in"
          description="Choose how Speakeasy signs in to each selected MCP server when the agent calls it. Open a row to manage its connection, or remove a server here."
        />
      )}
      <SignInPath hop="mcp" onTab={!showHeader} />
      {allServers && missing.length > 0 && (
        <Text role="alert" warning small>
          No usable connection available for:{" "}
          {missing.map((server) => server.name).join(", ")}.
        </Text>
      )}
      {oauth.blocked && (
        <Text role="alert" warning small>
          Allow popups, then try connecting again.
        </Text>
      )}
      {listAction && (
        <div className="flex items-center justify-between gap-3">
          <Text small muted>
            {servers.length === 1 ? "1 server" : `${servers.length} servers`}
          </Text>
          {listAction}
        </div>
      )}
      {addressesForAgent && addresses.status === "failed" && (
        <div className="flex items-center gap-2">
          <Text role="alert" warning small>
            Couldn't load the addresses these servers answer on.
          </Text>
          <Button variant="tertiary" size="xs" onClick={addresses.retry}>
            Try again
          </Button>
        </div>
      )}
      {addressesForAgent && addresses.status === "refused" && (
        <Text small muted>
          You don't have permission to see the addresses this agent can call.
        </Text>
      )}
      {/* Every row starts closed: its badge already says how Speakeasy signs
          in, and a row opens only to manage that connection. */}
      <Accordion
        type="multiple"
        value={openRows}
        onValueChange={setOpenRows}
        className="border-border border"
      >
        {servers.map((server) => {
          const connection = displayed.get(server.id);
          const shared =
            !server.issuerId || connection?.status === "not-required";
          // The agent's keys use a shared credential chosen on this row, so
          // nobody's own connection is needed for them.
          const choice = credentialChoice?.show(server.id)
            ? credentialChoice.value(server.id)
            : undefined;
          const sharedChosen = !shared && !!choice && choice !== ACCOUNT_CHOICE;
          const expired = connection?.status === "ended";
          const sessions =
            connection?.status === "ready" || connection?.status === "ended"
              ? connection.sessions
              : [];
          const session = sessions[0];
          const mine = session?.subjectUrn === `user:${user.id}`;
          // Another member's working connection is attached, and the
          // reader has their own for the same sign-in to use instead.
          const replaceable =
            onReplace && !shared && !sharedChosen
              ? replaceableConnection(connections, server.id, user.id)
              : undefined;
          // Another member's connection still works, so signing in from
          // this row connects the reader's own account in its place rather
          // than reauthenticating theirs.
          const othersWorking =
            !shared && !sharedChosen
              ? othersAttachedConnection(connections, server.id, user.id)
              : undefined;
          const owner =
            session?.subjectDisplayName ||
            session?.subjectEmail ||
            "Another member";
          // The agent has no working connection here, and the reader has one
          // they could give it.
          const assignable =
            !!onAssign &&
            !shared &&
            !sharedChosen &&
            assignableOwnConnection(connections, server.id);
          const label =
            shared || sharedChosen
              ? "Shared credential"
              : expired
                ? "Expired"
                : connection?.status === "ready"
                  ? mine
                    ? "Your connection"
                    : `${owner}'s connection`
                  : connection?.status === "checking" || !connection
                    ? "Checking connection…"
                    : connection.status === "error"
                      ? "Could not check connection"
                      : connection.status === "setup-required"
                        ? "Credential setup required"
                        : connection.status === "forbidden"
                          ? "Connection not visible to you"
                          : "Requires connection";
          const missingSignIns = sharedChosen
            ? null
            : missingSignInsSentence(server, connection);
          return (
            <AccordionItem
              key={server.id}
              value={server.id}
              className="px-4 data-[state=open]:bg-muted/30"
            >
              {/* Someone else's connection is marked by the lock on its
                  badge, not by tinting the row. */}
              <div className="flex items-center gap-3">
                <div className="min-w-0 flex-1">
                  <AccordionTrigger className="items-center hover:no-underline">
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-sm font-medium">
                        {server.name}
                      </span>
                    </span>
                    {session && !sharedChosen && (
                      <IdentityAvatar
                        label={
                          session.subjectDisplayName ||
                          session.subjectEmail ||
                          "Connection owner"
                        }
                        src={mine ? user.photoUrl : undefined}
                        className="size-7"
                        textClassName="text-xs"
                      />
                    )}
                    <Badge
                      // Blue, like the step's MCP sign-in arrow: each pill
                      // says how Speakeasy signs in to that server.
                      variant={
                        sharedChosen
                          ? "information"
                          : expired || connection?.status === "missing"
                            ? "warning"
                            : shared || connection?.status === "ready"
                              ? "information"
                              : "neutral"
                      }
                      size="sm"
                    >
                      {session && !mine && !sharedChosen && (
                        <LockKeyhole
                          className="mr-1 size-3"
                          aria-hidden="true"
                        />
                      )}
                      {session && mine && !expired && !sharedChosen && (
                        <Check className="mr-1 size-3" aria-hidden="true" />
                      )}
                      {expired && !sharedChosen && (
                        <AlertTriangle
                          className="mr-1 size-3"
                          aria-hidden="true"
                        />
                      )}
                      {label}
                    </Badge>
                  </AccordionTrigger>
                </div>
                <ServerInfoPopover server={server} />
                <Button
                  variant="tertiary"
                  size="sm"
                  aria-label={`Remove ${server.name}`}
                  title="Remove MCP server"
                  onClick={() => onRemove(server.id)}
                >
                  <X className="size-4" />
                </Button>
              </div>
              {addressesForAgent && (
                // Outside the trigger: it holds a link and copy buttons.
                <div className="-mt-2 pb-3">
                  <ServerAddresses
                    server={server}
                    addresses={addresses.byServer.get(server.id)}
                  />
                </div>
              )}
              <AccordionContent>
                {credentialChoice?.show(server.id) &&
                  (server.kind === "Remote" || server.kind === "Tunneled") &&
                  // Whether it signs in accounts is only known once its
                  // connection has been read.
                  (!server.issuerId ||
                    (connection !== undefined &&
                      connection.status !== "checking")) && (
                    <KeyCredentialChoice
                      className="pb-3"
                      serverId={server.id}
                      serverName={server.name}
                      // A server that signs each caller in also offers the
                      // account connected for the agent, beside its shared
                      // credentials.
                      // Only once its own auth says it signs each person in:
                      // an issuer alone does not, and offering the account
                      // there would default a key past its only credential.
                      accounts={
                        !!server.issuerId &&
                        !shared &&
                        (connection?.status === "missing" ||
                          connection?.status === "ready" ||
                          connection?.status === "ended" ||
                          // A read that failed and is being retried, or one
                          // the viewer may not make, keeps a personal
                          // connection already picked, rather than clearing
                          // it as no longer offered.
                          ((connection?.status === "error" ||
                            connection?.status === "forbidden") &&
                            choice === ACCOUNT_CHOICE))
                      }
                      pickSole
                      label={`Choose how the agent's keys sign in to ${server.name}`}
                      value={credentialChoice.value(server.id)}
                      onChange={(authClientId) =>
                        credentialChoice.onChange(server.id, authClientId)
                      }
                    />
                  )}
                {connection?.status === "forbidden" && !sharedChosen ? (
                  <Text small muted className="py-1">
                    You don't have permission to see which connection this agent
                    uses for {server.name}. Ask someone who manages the agent to
                    check it.
                  </Text>
                ) : shared || sharedChosen ? (
                  <Text small muted>
                    {sharedChosen
                      ? "The agent's keys use the shared credential chosen above. No personal connection is needed."
                      : "This server uses a shared credential. No personal connection is needed."}
                  </Text>
                ) : (
                  <div className="flex flex-wrap items-center gap-3 py-1">
                    <div className="min-w-0 flex-1">
                      <Text small warning={expired} className="text-sm">
                        {expired
                          ? mine
                            ? "Your connection has expired"
                            : `${owner}'s connection has expired`
                          : label}
                      </Text>
                      {session && (
                        <Text small muted className="mt-1 text-xs">
                          {connectionLifetimeLabel(connectionLifetime(session))}
                        </Text>
                      )}
                      {missingSignIns && (
                        <Text small muted className="mt-1 text-xs">
                          {missingSignIns}
                        </Text>
                      )}
                      {assignable && (
                        <Text small muted className="mt-1 text-xs">
                          You have a working connection to {server.name}. The
                          agent can use it only once you assign it.
                        </Text>
                      )}
                      {replaceable && (
                        <Text small muted className="mt-1 text-xs">
                          You have a working connection to {server.name}. The
                          agent uses it in place of{" "}
                          {replaceable.subjectDisplayName ||
                            replaceable.subjectEmail ||
                            "another member"}
                          &apos;s only once you choose it.
                        </Text>
                      )}
                    </div>
                    {assignable && (
                      <Button
                        size="xs"
                        variant="primary"
                        disabled={assigning?.has(server.id)}
                        onClick={() => onAssign?.(server.id)}
                      >
                        {assigning?.has(server.id)
                          ? "Assigning…"
                          : "Use your connection"}
                      </Button>
                    )}
                    {replaceable && (
                      <Button
                        size="xs"
                        variant="secondary"
                        disabled={assigning?.has(server.id)}
                        onClick={() => onReplace?.(server.id, replaceable.id)}
                      >
                        {assigning?.has(server.id)
                          ? "Assigning…"
                          : "Use your connection instead"}
                      </Button>
                    )}
                    {connection?.status === "setup-required" && (
                      <Text small muted>
                        Finish configuring this server’s credentials.{" "}
                        <IdentityRepairLink server={server} />
                      </Text>
                    )}
                    {connection?.status !== "setup-required" &&
                      connection?.status !== "error" &&
                      connection?.status !== "checking" &&
                      connection &&
                      !assignable &&
                      !replaceable &&
                      server.connectUrl && (
                        <Button
                          size="xs"
                          variant={
                            expired || !session ? "primary" : "secondary"
                          }
                          onClick={() => {
                            // Opens the sign-in the row shows, so a
                            // replacement signs in to the same registration
                            // it is checked against when the popup closes.
                            const url = new URL(server.connectUrl!);
                            if (session?.remoteSessionClientId) {
                              url.searchParams.set(
                                "reauthenticate_client_id",
                                session.remoteSessionClientId,
                              );
                            }
                            if (oauth.open(url.toString()))
                              connecting.current = {
                                server: server.id,
                                replaces: othersWorking,
                              };
                          }}
                        >
                          {session && !othersWorking
                            ? "Reauthenticate"
                            : othersWorking
                              ? "Connect your account"
                              : "Connect account"}
                        </Button>
                      )}
                    {connection?.status !== "setup-required" &&
                      !server.connectUrl &&
                      !session &&
                      !assignable && (
                        <Text small muted>
                          Connection setup is unavailable for this server.
                        </Text>
                      )}
                    <Button
                      variant="tertiary"
                      size="sm"
                      aria-label={`Refresh ${server.name} connection status`}
                      title="Refresh connection status"
                      aria-busy={refreshing === server.id}
                      disabled={refreshing !== null}
                      onClick={() => {
                        void refresh(server.id, server.name);
                      }}
                    >
                      <RefreshCw
                        className={cn(
                          "size-4",
                          refreshing === server.id && "animate-spin",
                        )}
                      />
                    </Button>
                  </div>
                )}
              </AccordionContent>
            </AccordionItem>
          );
        })}
      </Accordion>
    </div>
  );
}
