import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { Skeleton } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import type { UserSessionIssuerAuthorizationServerModeImpact } from "@gram/client/models/components/usersessionissuerauthorizationservermodeimpact.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useOrganizationUserSessionIssuerAuthorizationServerModeImpact } from "@gram/client/react-query/organizationUserSessionIssuerAuthorizationServerModeImpact.js";
import { setOrganizationUserSessionIssuerData } from "@gram/client/react-query/organizationUserSessionIssuer.js";
import { useSetOrganizationUserSessionIssuerAuthorizationServerModeMutation } from "@gram/client/react-query/setOrganizationUserSessionIssuerAuthorizationServerMode.js";
import { invalidateAllWorkloadTokenEndpoints } from "@gram/client/react-query/workloadTokenEndpoints.js";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { invalidateIssuers } from "./invalidateIssuers";

export type AuthorizationServerMode = "endpoint" | "shared";

/**
 * Confirms switching an MCP sign-in between one authorization server per MCP
 * server and a shared one. Every attached MCP server sends clients somewhere
 * new, so the server's preview says what keeps working and what doesn't
 * before anything changes.
 */
export function AuthorizationServerModeDialog({
  issuer,
  mode,
  onClose,
}: {
  issuer: UserSessionIssuer;
  /** The mode to switch to. */
  mode: AuthorizationServerMode;
  onClose: () => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const toShared = mode === "shared";
  const impact = useOrganizationUserSessionIssuerAuthorizationServerModeImpact(
    { id: issuer.id, authorizationServerMode: mode },
    undefined,
    { throwOnError: false, retry: false },
  );
  const switchMode =
    useSetOrganizationUserSessionIssuerAuthorizationServerModeMutation({
      onSuccess: async (switched) => {
        toast.success(
          switched.authorizationServerMode === "shared"
            ? `${switched.slug} now uses a shared sign-in`
            : `${switched.slug} now uses one sign-in per MCP server`,
        );
        // The page shows the switched mode even if its refetch fails, so
        // the reverse switch stays within reach.
        setOrganizationUserSessionIssuerData(queryClient, [{ id: issuer.id }], {
          ...issuer,
          ...switched,
        });
        onClose();
        await Promise.all([
          invalidateIssuers(queryClient),
          // Workload setup offers each sign-in's token endpoint, which moves.
          invalidateAllWorkloadTokenEndpoints(queryClient, {
            refetchType: "all",
          }),
        ]);
      },
    });

  // Only a check that just finished counts: a refetch in flight, or one
  // paused while offline, would let the admin confirm against old numbers.
  const preview =
    impact.isSuccess && impact.fetchStatus === "idle" ? impact.data : undefined;

  let error: string | undefined;
  if (switchMode.isError) {
    const status =
      switchMode.error instanceof GramError
        ? switchMode.error.statusCode
        : undefined;
    if (status === 400) {
      error =
        "This deployment can't serve a shared sign-in for it. Contact Speakeasy support.";
    } else {
      error = "Couldn't switch it. Try again.";
    }
  }

  return (
    <ConfirmDialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      title={
        toShared
          ? `Switch ${issuer.slug} to a shared sign-in?`
          : `Switch ${issuer.slug} to one sign-in per MCP server?`
      }
      description={
        toShared
          ? "Its MCP servers will send clients to one sign-in address instead of their own."
          : "Its MCP servers will sign clients in at their own addresses instead of the shared one."
      }
      confirmLabel="Switch"
      pendingLabel="Switching…"
      confirmVariant={toShared ? "primary" : "destructive-primary"}
      isPending={switchMode.isPending}
      confirmDisabled={!preview?.changes || !!preview.unavailableReason}
      error={error}
      onConfirm={() =>
        switchMode.mutate({
          request: {
            setAuthorizationServerModeRequestBody: {
              id: issuer.id,
              authorizationServerMode: mode,
            },
          },
        })
      }
    >
      {impact.isError ? (
        <Text>Couldn't check what switching changes. Close and try again.</Text>
      ) : impact.fetchStatus === "paused" ? (
        <Text>You're offline. Reconnect to check what switching changes.</Text>
      ) : impact.fetchStatus === "fetching" ? (
        <div role="status" aria-label="Checking impact">
          <Skeleton className="h-5 w-3/4" />
        </div>
      ) : preview ? (
        <ImpactList impact={preview} toShared={toShared} />
      ) : null}
    </ConfirmDialog>
  );
}

function ImpactList({
  impact,
  toShared,
}: {
  impact: UserSessionIssuerAuthorizationServerModeImpact;
  toShared: boolean;
}): JSX.Element {
  if (!impact.changes) {
    return <Text>Nothing changes: it already uses this mode.</Text>;
  }
  if (impact.unavailableReason === "shared_unavailable") {
    return (
      <Text>
        This deployment can't serve a shared sign-in for it. Contact Speakeasy
        support.
      </Text>
    );
  }
  const servers = `${impact.mcpServerCount} ${impact.mcpServerCount === 1 ? "MCP server is" : "MCP servers are"} attached. Clients that reach one over a private network keep signing in at its own address.`;
  const lines: string[] = [];
  if (toShared) {
    lines.push(
      `Clients will sign in at ${impact.authorizationServerAfter} instead of each MCP server's own address.`,
      servers,
      "Clients signed in now stay signed in.",
    );
  } else {
    lines.push(
      impact.authorizationServerBefore
        ? `Clients will sign in at each MCP server's own address instead of ${impact.authorizationServerBefore}.`
        : "Clients will sign in at each MCP server's own address.",
      servers,
    );
    if (impact.reauthorizationSessionCount > 0) {
      lines.push(
        `${impact.reauthorizationSessionCount} signed-in ${impact.reauthorizationSessionCount === 1 ? "session" : "sessions"} must sign in again when their access expires.`,
      );
    }
    lines.push(
      "Workloads using a token for all its MCP servers, including Claude Tag without a Resource, stop working at once.",
      "Workloads may need reconfiguration.",
    );
  }
  if (impact.servesOrganizationGateway) {
    lines.push(
      "It's the Project Gateway's sign-in, so the gateway's sign-in address changes too.",
    );
    if (!toShared) {
      lines.push(
        "Assistants on the Kit runtime stop working: they need the Project Gateway's sign-in to be shared.",
      );
    }
  }
  if (impact.enterpriseManagedAuthConfigured) {
    lines.push(
      toShared
        ? "Update the identity provider set up for Enterprise Managed Auth with the new address."
        : "Update the identity provider set up for Enterprise Managed Auth with each MCP server's address.",
    );
  }
  if (!toShared && impact.issuer.issuerUrlPinned) {
    lines.push("Switching back later restores the same shared address.");
  }
  return (
    <ul className="list-disc space-y-2 pl-5">
      {lines.map((line) => (
        <li key={line}>
          <Text className="break-words">{line}</Text>
        </li>
      ))}
    </ul>
  );
}
