import { useCallback } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useSdkClient } from "@/contexts/Sdk";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient";
import type { Gram } from "@gram/client";
import { queryKeyServerClientAssociations } from "@gram/client/react-query/serverClientAssociations";
import { queryKeyRemoteSessionClient } from "@gram/client/react-query/remoteSessionClient";
import { queryKeyMcpServerAuthentication } from "@gram/client/react-query/mcpServerAuthentication";

function associationOptions(sdk: Gram, serverId: string) {
  return {
    queryKey: queryKeyServerClientAssociations({ mcpServerId: serverId }),
    queryFn: () =>
      sdk.remoteSessions.listServerClientAssociations({
        mcpServerId: serverId,
      }),
    staleTime: 0,
  };
}
function authenticationOptions(sdk: Gram, serverId: string) {
  return {
    queryKey: queryKeyMcpServerAuthentication({ mcpServerId: serverId }),
    queryFn: () =>
      sdk.authClients.getMcpServerAuthentication({ mcpServerId: serverId }),
    staleTime: 0,
  };
}
function clientOptions(sdk: Gram, id: string) {
  return {
    queryKey: queryKeyRemoteSessionClient({ id }),
    queryFn: () => sdk.remoteSessionClients.get({ id }),
    staleTime: 0,
  };
}
function matchesIssuer(value: string, issuer: string): boolean {
  try {
    const url = new URL(value);
    const expected = new URL(issuer);
    return (
      url.origin === expected.origin &&
      url.pathname.replace(/\/+$/, "") ===
        expected.pathname.replace(/\/+$/, "") &&
      !url.search &&
      !url.hash &&
      !url.username &&
      !url.password
    );
  } catch {
    return false;
  }
}

function acceptsTokenMethod(
  client: RemoteSessionClient,
  acceptedMethods: readonly string[] | undefined,
): boolean {
  return (
    acceptedMethods === undefined ||
    (client.tokenEndpointAuthMethod !== undefined &&
      acceptedMethods.includes(client.tokenEndpointAuthMethod))
  );
}

type ClientConfiguration = { client: RemoteSessionClient; serverCount: number };

/** A secret-free configuration view backed by the same queries as Identity Settings. */
export function useServerClientConfiguration(
  serverId: string,
  issuer: string,
  requireEnabledCredential = false,
  acceptedTokenEndpointAuthMethods?: readonly string[],
): {
  data: ClientConfiguration | null;
  isSuccess: boolean;
  isLoading: boolean;
  isError: boolean;
  error: Error | null;
  refetch: () => Promise<ClientConfiguration | null>;
} {
  const sdk = useSdkClient();
  const cache = useQueryClient();
  const associations = useQuery({
    ...associationOptions(sdk, serverId),
    retry: false,
    throwOnError: false,
  });
  const authentication = useQuery({
    ...authenticationOptions(sdk, serverId),
    enabled: requireEnabledCredential,
    retry: false,
    throwOnError: false,
  });
  const enabledOffers =
    authentication.data?.clients.filter(
      (credential) => credential.enabled && credential.remoteSessionClientId,
    ) ?? [];
  const enabledClientIds = new Set(
    enabledOffers.map(
      (credential) => credential.remoteSessionClientId as string,
    ),
  );
  const association = associations.data?.associations.find(
    (candidate) =>
      matchesIssuer(candidate.issuerUrl, issuer) &&
      (!requireEnabledCredential ||
        enabledClientIds.has(candidate.remoteSessionClientId)),
  );
  const client = useQuery({
    ...clientOptions(sdk, association?.remoteSessionClientId ?? ""),
    enabled: !!association,
    retry: false,
    throwOnError: false,
  });
  const associationIsCompatible =
    !!association &&
    !!client.data &&
    acceptsTokenMethod(client.data, acceptedTokenEndpointAuthMethods);
  const offeredConfigurationKey = [
    "enabled-server-client-configuration",
    serverId,
    issuer,
    enabledOffers.map((credential) => [
      credential.remoteSessionClientId,
      credential.updatedAt,
    ]),
    acceptedTokenEndpointAuthMethods,
  ] as const;
  const offeredConfiguration = useQuery({
    queryKey: offeredConfigurationKey,
    queryFn: async (): Promise<ClientConfiguration | null> => {
      let incompatibleConfiguration: ClientConfiguration | null = null;
      for (const credential of enabledOffers) {
        const candidate = await cache.fetchQuery(
          clientOptions(sdk, credential.remoteSessionClientId as string),
        );
        const candidateIssuer = await sdk.remoteSessionIssuers.get({
          id: candidate.remoteSessionIssuerId,
        });
        if (!matchesIssuer(candidateIssuer.issuer, issuer)) continue;
        const configuration = {
          client: candidate,
          serverCount: credential.servers.length,
        };
        if (acceptsTokenMethod(candidate, acceptedTokenEndpointAuthMethods))
          return configuration;
        incompatibleConfiguration ??= configuration;
      }
      return incompatibleConfiguration;
    },
    enabled:
      requireEnabledCredential &&
      associations.isSuccess &&
      authentication.isSuccess &&
      (!association || (client.isSuccess && !associationIsCompatible)) &&
      enabledOffers.length > 0,
    retry: false,
    throwOnError: false,
    staleTime: 0,
  });
  // Sensitive writes need a fresh read even when Settings has populated the cache.
  const refetch = useCallback(async () => {
    const associations = associationOptions(sdk, serverId);
    // Do not join a request started before an identity/configuration change.
    await cache.cancelQueries({ queryKey: associations.queryKey, exact: true });
    const fresh = await cache.fetchQuery(associations);
    const authentication = authenticationOptions(sdk, serverId);
    if (requireEnabledCredential)
      await cache.cancelQueries({
        queryKey: authentication.queryKey,
        exact: true,
      });
    const freshAuthentication = requireEnabledCredential
      ? await cache.fetchQuery(authentication)
      : null;
    const freshEnabledOffers =
      freshAuthentication?.clients.filter(
        (credential) => credential.enabled && credential.remoteSessionClientId,
      ) ?? [];
    const enabledClientIds = requireEnabledCredential
      ? new Set(
          freshEnabledOffers.map(
            (credential) => credential.remoteSessionClientId as string,
          ),
        )
      : null;
    let incompatibleConfiguration: ClientConfiguration | null = null;
    for (const association of fresh.associations) {
      if (
        !matchesIssuer(association.issuerUrl, issuer) ||
        (enabledClientIds &&
          !enabledClientIds.has(association.remoteSessionClientId))
      )
        continue;
      const client = clientOptions(sdk, association.remoteSessionClientId);
      await cache.cancelQueries({ queryKey: client.queryKey, exact: true });
      const candidate = await cache.fetchQuery(client);
      const configuration = {
        client: candidate,
        serverCount: association.serverCount,
      };
      if (acceptsTokenMethod(candidate, acceptedTokenEndpointAuthMethods))
        return configuration;
      incompatibleConfiguration ??= configuration;
    }
    for (const credential of freshEnabledOffers) {
      const client = clientOptions(
        sdk,
        credential.remoteSessionClientId as string,
      );
      await cache.cancelQueries({ queryKey: client.queryKey, exact: true });
      const candidate = await cache.fetchQuery(client);
      const candidateIssuer = await sdk.remoteSessionIssuers.get({
        id: candidate.remoteSessionIssuerId,
      });
      if (matchesIssuer(candidateIssuer.issuer, issuer)) {
        const result = {
          client: candidate,
          serverCount: credential.servers.length,
        };
        if (!acceptsTokenMethod(candidate, acceptedTokenEndpointAuthMethods)) {
          incompatibleConfiguration ??= result;
          continue;
        }
        cache.setQueryData(
          [
            "enabled-server-client-configuration",
            serverId,
            issuer,
            freshEnabledOffers.map((offer) => [
              offer.remoteSessionClientId,
              offer.updatedAt,
            ]),
            acceptedTokenEndpointAuthMethods,
          ],
          result,
        );
        return result;
      }
    }
    cache.setQueryData(
      [
        "enabled-server-client-configuration",
        serverId,
        issuer,
        freshEnabledOffers.map((offer) => [
          offer.remoteSessionClientId,
          offer.updatedAt,
        ]),
        acceptedTokenEndpointAuthMethods,
      ],
      incompatibleConfiguration,
    );
    return incompatibleConfiguration;
  }, [
    cache,
    sdk,
    serverId,
    issuer,
    requireEnabledCredential,
    acceptedTokenEndpointAuthMethods,
  ]);
  return {
    data:
      association && client.data && associationIsCompatible
        ? { client: client.data, serverCount: association.serverCount }
        : (offeredConfiguration.data ?? null),
    isSuccess:
      associations.isSuccess &&
      (!requireEnabledCredential || authentication.isSuccess) &&
      (association && (!client.isSuccess || associationIsCompatible)
        ? client.isSuccess
        : !requireEnabledCredential ||
          enabledOffers.length === 0 ||
          offeredConfiguration.isSuccess),
    isLoading:
      associations.isPending ||
      (requireEnabledCredential && authentication.isPending) ||
      (!!association && client.isPending) ||
      (requireEnabledCredential &&
        (!association || (client.isSuccess && !associationIsCompatible)) &&
        enabledOffers.length > 0 &&
        offeredConfiguration.isPending),
    isError:
      associations.isError ||
      (requireEnabledCredential && authentication.isError) ||
      (!!association && client.isError) ||
      ((!association || (client.isSuccess && !associationIsCompatible)) &&
        offeredConfiguration.isError),
    error:
      associations.error ??
      (requireEnabledCredential ? authentication.error : null) ??
      (association && (client.isError || associationIsCompatible)
        ? client.error
        : offeredConfiguration.error),
    refetch,
  };
}
