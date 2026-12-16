import { Button } from "@/components/ui/Button";
import { useOrganizationRemoteSessionClientDelegationStatus } from "@gram/client/react-query/organizationRemoteSessionClientDelegationStatus.js";

function outcome(status: string): string {
  switch (status) {
    case "durable_credential_present":
      return "Refresh credential obtained";
    case "assertion_only":
      return "Sign-in assertion only. No refresh credential available.";
    case "offline_unsupported":
      return "Offline access unsupported. Check provider capabilities.";
    case "offline_not_requested":
      return "Offline access not requested. Check the configured scopes.";
    case "refused":
      return "Refresh credential requested but not issued. Check the refresh token grant, offline access consent, assignments and provider policy.";
    case "reauthentication_required":
      return "Reconnect required. Sign in again if the credential expired or was revoked.";
    case "temporary_failure":
      return "Temporary failure. Check provider availability and try again later.";
    case "configuration_failure":
      return "Configuration failed at last observation. Check the client settings.";
    default:
      return "Unknown outcome";
  }
}

export function DelegationStatus({
  clientId,
}: {
  clientId: string;
}): JSX.Element {
  const query = useOrganizationRemoteSessionClientDelegationStatus(
    { id: clientId },
    undefined,
    { throwOnError: false, retry: false, staleTime: 0 },
  );
  const status = query.data;
  return (
    <section
      aria-label="Delegation status"
      className="flex flex-col gap-2 text-sm"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <strong>Delegation · last 30 days</strong>
        <Button
          variant="secondary"
          disabled={query.isFetching}
          onClick={() => void query.refetch()}
        >
          <Button.Text>Reload status</Button.Text>
        </Button>
      </div>
      <p className="text-muted-foreground">
        Latest outcome per person for this client configuration. Sign-in can
        succeed without renewal. A refresh exchange does not prove a usable
        sign-in assertion was renewed. Reloading reads observations only.
      </p>
      <div role="status" aria-busy={query.isFetching}>
        {query.isError ? (
          "Could not load delegation status. Reload to try again."
        ) : !status || query.isFetching ? (
          "Loading delegation status…"
        ) : status.status === "configuration_failure" ? (
          "Current configuration invalid. Check the registration, scopes and authentication settings."
        ) : status.status === "unknown" ? (
          "Not yet observed"
        ) : status.status !== "observed" ? (
          "Unknown delegation status"
        ) : (
          <>
            {status.observations.length > 1 && (
              <strong>Partial results · mixed outcomes</strong>
            )}
            <ul className="space-y-2">
              {status.observations.map((row) => (
                <li key={row.status}>
                  <p>
                    {row.count} · {outcome(row.status)}
                  </p>
                  {row.lastObservedAt && (
                    <p>Last observed: {row.lastObservedAt.toLocaleString()}</p>
                  )}
                  {row.lastCredentialObtainedAt && (
                    <p>
                      Last credential obtained:{" "}
                      {row.lastCredentialObtainedAt.toLocaleString()}
                    </p>
                  )}
                  {row.lastRefreshSucceededAt ? (
                    <p>
                      Last successful refresh exchange:{" "}
                      {row.lastRefreshSucceededAt.toLocaleString()}
                    </p>
                  ) : (
                    <p>No successful refresh exchange observed</p>
                  )}
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
    </section>
  );
}
