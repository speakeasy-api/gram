import { useQueries } from "@tanstack/react-query";
import type { RemoteSession } from "@gram/client/models/components/remotesession.js";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import { queryKeyMcpServerAuthentication } from "@gram/client/react-query/mcpServerAuthentication.js";
import { useOrganization, useSession } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { collectPageItems } from "@/components/sessions/collectPageItems";
import { connectionLifetime } from "@/components/sessions/connection-lifetime";
import { isForbiddenError } from "@/lib/errors";
import {
  offersPersonalSignIn,
  usesTypedOwnerConnections,
  serverConnection,
  serverSignIns,
  userSubject,
  type ServerConnection,
  type ServerSignIn,
} from "./ownerConnections";
import type { InventoryServer } from "./useServerInventory";

export interface OwnerConnections {
  /** Per server id, for the servers that authorize each person separately. */
  byServer: Map<string, ServerConnection>;
  /** Actual assignments only; candidates must not appear connected in edit summaries. */
  assignedByServer?: Map<string, ServerConnection>;
  /**
   * The reader's own working sessions for each server's personal sign-ins,
   * without the agent's attachments, which `byServer` also counts. Absent
   * for a server until its sessions and sign-ins are read.
   */
  ownByServer?: Map<string, RemoteSession[]>;
  /** Re-read assignments and the caller's connections, after they sign in elsewhere. */
  refetch: () => Promise<void>;
}

/**
 * The signed-in person's own connections to the servers that authorize each
 * person separately, read for a new agent they are about to own.
 *
 * The agent does not exist yet, so this reads the person's sessions in each
 * server's project. Proxied servers choose among their own offers, while hosted
 * servers still use their issuer's registrations. Saving rechecks eligibility
 * with the attachment API and keeps existing, usable attachments.
 */
export function useOwnerConnections(
  servers: InventoryServer[],
  enabled: boolean,
  agentId?: string,
): OwnerConnections {
  const sdk = useSdkClient();
  const organization = useOrganization();
  const { user } = useSession();
  const personal = servers.filter((server) => server.issuerId);
  const projects = [...new Set(personal.map((server) => server.projectSlug))];
  const issuers = [
    ...new Map(
      personal.map((server) => [
        `${server.projectSlug}:${server.issuerId}`,
        {
          gramProject: server.projectSlug,
          userSessionIssuerId: server.issuerId!,
        },
      ]),
    ).values(),
  ];
  const ownerScope = { organizationId: organization.id, userId: user.id };
  // Shares its cache with the server's info popover, which reads the same.
  const auth = useQueries({
    queries: personal.map((server) => ({
      queryKey: queryKeyMcpServerAuthentication({ mcpServerId: server.id }),
      queryFn: ({ signal }: { signal: AbortSignal }) =>
        sdk.authClients.getMcpServerAuthentication(
          { mcpServerId: server.id },
          undefined,
          { signal },
        ),
      enabled,
      retry: false,
      throwOnError: false,
    })),
  });
  /**
   * Whether a server's own auth clients settle that it needs no person. A
   * failed re-read does not count, even with an earlier answer cached.
   */
  const shared = (server: InventoryServer): boolean => {
    const read = auth[personal.indexOf(server)];
    return !!read?.data && !read.isError && !offersPersonalSignIn(read.data);
  };
  const sessions = useQueries({
    queries: projects.map((gramProject) => ({
      queryKey: ["owner-connections", "sessions", ownerScope, gramProject],
      queryFn: ({ signal }: { signal: AbortSignal }) =>
        collectPageItems(
          sdk.remoteSessions.list(
            { gramProject, subjectUrn: userSubject(user.id) },
            undefined,
            { signal },
          ),
        ),
      enabled,
      retry: false,
      throwOnError: false,
    })),
  });
  const readsHostedClients = (request: (typeof issuers)[number]) =>
    enabled &&
    personal.some(
      (server) =>
        !usesTypedOwnerConnections(server) &&
        server.projectSlug === request.gramProject &&
        server.issuerId === request.userSessionIssuerId,
    );
  const clients = useQueries({
    queries: issuers.map((request) => ({
      queryKey: ["owner-connections", "clients", ownerScope, request],
      queryFn: ({ signal }: { signal: AbortSignal }) =>
        collectPageItems(
          sdk.remoteSessionClients.list(request, undefined, { signal }),
        ),
      enabled: readsHostedClients(request),
      retry: false,
      throwOnError: false,
    })),
  });

  const bindings = useQueries({
    queries: issuers.map((request) => ({
      queryKey: ["owner-connections", "bindings", ownerScope, agentId, request],
      queryFn: ({ signal }: { signal: AbortSignal }) =>
        sdk.remoteSessions.listBindings(
          { ...request, principalId: agentId! },
          undefined,
          { signal },
        ),
      enabled: enabled && !!agentId,
      retry: false,
      throwOnError: false,
    })),
  });
  const issuerIndex = (server: InventoryServer) =>
    issuers.findIndex(
      (issuer) =>
        issuer.gramProject === server.projectSlug &&
        issuer.userSessionIssuerId === server.issuerId,
    );
  /**
   * Whether the viewer may not read the agent's attachments on a server's
   * issuer. Their own connection is still read and shown; only the agent's
   * assignment is unknown to them.
   */
  const bindingsHidden = (server: InventoryServer): boolean => {
    const read = bindings[issuerIndex(server)];
    return !!agentId && !!read?.isError && isForbiddenError(read.error);
  };
  /**
   * What people call each upstream registration, read from the auth clients
   * of every listed server. An issuer shared across the organization lists
   * registrations that belong to other servers, and those servers' own auth
   * clients are where the name a person recognizes, such as "Stripe", lives.
   * One registration can sit under several auth clients; when they disagree
   * on its name none of them wins, and the registration's own display name is
   * used instead, whatever order the reads land in.
   */
  const signInNames = new Map<string, string | null>();
  for (const read of auth) {
    for (const client of read.data?.clients ?? []) {
      if (!client.remoteSessionClientId || !client.name) continue;
      const known = signInNames.get(client.remoteSessionClientId);
      signInNames.set(
        client.remoteSessionClientId,
        known === undefined || known === client.name ? client.name : null,
      );
    }
  }
  const signIns = (
    server: InventoryServer,
  ): { data?: ServerSignIn[]; isError: boolean; anyOne: boolean } => {
    const authRead = auth[personal.indexOf(server)];
    if (usesTypedOwnerConnections(server)) {
      const data = authRead?.data && serverSignIns(authRead.data);
      return {
        data: data?.map((signIn) => ({
          ...signIn,
          name: signInNames.get(signIn.id) === null ? undefined : signIn.name,
        })),
        isError: !!authRead?.isError,
        anyOne: true,
      };
    }
    // Hosted servers still use their inbound session issuer's registrations.
    const read = clients[issuerIndex(server)];
    return {
      data: read?.data?.map((client: RemoteSessionClient) => ({
        id: client.id,
        credentialOwner: client.credentialOwner,
        name: signInNames.get(client.id) ?? client.displayName,
      })),
      isError: !!read?.isError,
      anyOne: false,
    };
  };
  const byServer = new Map<string, ServerConnection>();
  const ownByServer = new Map<string, RemoteSession[]>();
  for (const server of personal) {
    if (shared(server)) {
      byServer.set(server.id, { status: "not-required" });
      continue;
    }
    const authRead = auth[personal.indexOf(server)];
    const sessionRead = sessions[projects.indexOf(server.projectSlug)];
    const clientRead = signIns(server);
    // An attachment the viewer may not read is no failure of their own
    // connection, which is read without it.
    const hidden = bindingsHidden(server);
    const bindingRead = hidden ? undefined : bindings[issuerIndex(server)];
    if (
      authRead?.isError ||
      sessionRead?.isError ||
      clientRead.isError ||
      (agentId && !hidden && bindingRead?.isError)
    ) {
      byServer.set(server.id, { status: "error" });
      continue;
    }
    if (
      usesTypedOwnerConnections(server) &&
      authRead?.data &&
      !clientRead.data
    ) {
      byServer.set(server.id, { status: "setup-required" });
      continue;
    }
    if (
      !authRead?.data ||
      !sessionRead?.data ||
      !clientRead.data ||
      (agentId && !hidden && !bindingRead?.data)
    ) {
      byServer.set(server.id, { status: "checking" });
      continue;
    }
    const personalSignIns = new Set(
      clientRead.data
        .filter((client) => client.credentialOwner !== "self")
        .map((client) => client.id),
    );
    ownByServer.set(
      server.id,
      sessionRead.data.filter(
        (session) =>
          session.subjectUrn === userSubject(user.id) &&
          personalSignIns.has(session.remoteSessionClientId) &&
          connectionLifetime(session).kind !== "ended",
      ),
    );
    // The issuer a connection was made through is provenance. Match the
    // registration offered by this server, including gateway-made sessions.
    byServer.set(
      server.id,
      serverConnection(
        clientRead.data,
        [
          ...(bindingRead?.data?.items ?? []).flatMap((binding) =>
            binding.remoteSession ? [binding.remoteSession] : [],
          ),
          ...sessionRead.data,
        ],
        undefined,
        { anyOne: clientRead.anyOne },
      ),
    );
  }
  const assignedByServer = agentId ? new Map(byServer) : undefined;
  if (assignedByServer) {
    for (const server of personal) {
      // Shared needs no assignment, and until the server's auth is read its
      // checking or error state stands.
      const authRead = auth[personal.indexOf(server)];
      if (shared(server) || !authRead?.data || authRead.isError) continue;
      if (bindingsHidden(server)) {
        // A failed read of the viewer's own connection stays an error: it
        // is theirs to retry, and the tab counts it.
        const status = byServer.get(server.id)?.status;
        if (status !== "error" && status !== "setup-required") {
          assignedByServer.set(server.id, { status: "forbidden" });
        }
        continue;
      }
      const clientsRead = signIns(server);
      const bindingRead = bindings[issuerIndex(server)];
      if (
        !clientsRead.data ||
        !bindingRead?.data ||
        clientsRead.isError ||
        bindingRead.isError
      )
        continue;
      // An attachment whose session is gone leaves its sign-in unserved, but
      // where any one sign-in serves, the others decide below.
      if (
        !clientsRead.anyOne &&
        bindingRead.data.items.some((binding) => !binding.remoteSession)
      ) {
        assignedByServer.set(server.id, { status: "missing" });
        continue;
      }
      assignedByServer.set(
        server.id,
        serverConnection(
          clientsRead.data,
          bindingRead.data.items.flatMap((binding) =>
            binding.remoteSession ? [binding.remoteSession] : [],
          ),
          undefined,
          { anyOne: clientsRead.anyOne },
        ),
      );
    }
  }
  return {
    byServer,
    assignedByServer,
    ownByServer,
    refetch: async () => {
      await Promise.all(
        [
          ...sessions,
          ...clients.filter((_, index) => readsHostedClients(issuers[index]!)),
          ...(agentId ? bindings : []),
          // A server's auth does not change when someone signs in, but a
          // failed read gets another try.
          ...auth.filter((read) => read.isError),
        ].map((read) => read.refetch()),
      );
    },
  };
}
