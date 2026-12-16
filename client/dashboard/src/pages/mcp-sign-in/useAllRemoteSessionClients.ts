import { useEffect, useMemo } from "react";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import { useOrganizationRemoteSessionClientsInfinite } from "@gram/client/react-query/organizationRemoteSessionClients.js";

/** Fetches every page; a failed page stops the walk and surfaces as `error`. */
export function useFetchAllPages(query: {
  isPending: boolean;
  error: Error | null;
  hasNextPage: boolean;
  isFetching: boolean;
  isFetchNextPageError: boolean;
  fetchNextPage: () => Promise<unknown>;
}): { isPending: boolean; error: Error | null } {
  const { hasNextPage, isFetching, isFetchNextPageError, fetchNextPage } =
    query;
  useEffect(() => {
    if (hasNextPage && !isFetching && !isFetchNextPageError) {
      void fetchNextPage();
    }
  }, [hasNextPage, isFetching, isFetchNextPageError, fetchNextPage]);
  return {
    isPending: query.isPending || (hasNextPage && !isFetchNextPageError),
    error: query.error,
  };
}

/** Every client of the connection's issuer (a remote_session_issuers row), across all pages. */
export function useAllRemoteSessionClients(issuerId: string): {
  clients: RemoteSessionClient[];
  isPending: boolean;
  isSuccess: boolean;
  error: Error | null;
} {
  const query = useOrganizationRemoteSessionClientsInfinite(
    { issuerId },
    undefined,
    { throwOnError: false, retry: false },
  );
  const status = useFetchAllPages(query);
  const clients = useMemo(
    () =>
      query.data?.pages.flatMap((page) =>
        page.result.items.map((item) => item.client),
      ) ?? [],
    [query.data],
  );
  return {
    clients,
    ...status,
    isSuccess: !status.isPending && status.error == null,
  };
}
