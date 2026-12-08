import { organizationRemoteSessionClientsGetDeletePreflight } from "@gram/client/funcs/organizationRemoteSessionClientsGetDeletePreflight";
import { useGramContext } from "@gram/client/react-query/_context.js";
import { unwrapAsync } from "@gram/client/types/fp";
import { useQuery } from "@tanstack/react-query";

/**
 * Whether identity chaining uses a Client, read from the delete pre-flight's
 * link count. It has its own cache entry so it never shares (or leaves
 * stale) the delete dialog's impact check.
 */
export function useIdentityChainingCheck(
  clientId: string,
  { enabled }: { enabled: boolean },
): {
  /** Not loaded yet, including while disabled. */
  pending: boolean;
  /** The latest check failed. */
  failed: boolean;
  /** Whether an identity-chaining link uses the Client. */
  linked: boolean;
  retry: () => void;
} {
  const gram = useGramContext();
  const query = useQuery({
    queryKey: ["clientSessionLimitsBindingCheck", clientId],
    queryFn: ({ signal }) =>
      unwrapAsync(
        organizationRemoteSessionClientsGetDeletePreflight(
          gram,
          { id: clientId },
          undefined,
          { fetchOptions: { signal } },
        ),
      ),
    enabled,
    retry: false,
    throwOnError: false,
  });
  return {
    pending: query.isPending,
    failed: query.isError,
    linked: (query.data?.emaBindingCount ?? 0) > 0,
    retry: () => void query.refetch(),
  };
}
