import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { RequireScope } from "@/components/require-scope";
import { McpSignInSelect } from "@/components/mcp-sign-in-select";
import { Button } from "@/components/ui/Button";
import { Spinner } from "@/components/ui/Spinner";
import { FieldError } from "@/components/ui/Field";
import { Text } from "@/components/ui/Text";
import { Skeleton } from "@/components/ui/Skeleton";
import { useRoutes } from "@/routes";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { invalidateAllUserSessionIssuer } from "@gram/client/react-query/userSessionIssuer.js";
import { invalidateAllUserSessionIssuers } from "@gram/client/react-query/userSessionIssuers.js";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Settings } from "lucide-react";
import { useEffect, useState } from "react";
import { Link } from "react-router";
import { toast } from "sonner";
import { AuthRow, RowSave } from "./AuthRow";
import type { AuthTarget } from "./authTarget";
import { ChangeIssuerConfirmDialog } from "./ChangeIssuerConfirmDialog";
import { CONFIG_WRITE_META } from "@/lib/config-write";
import { sessionLifetimeSentence } from "@/components/sessions/sessionLifetime";

export function McpSignInField({
  triggerRef,
  target,
  issuers,
  isLoading,
  isError,
  label = "MCP sign-in",
  onPendingChange,
}: {
  triggerRef?: React.Ref<HTMLButtonElement>;
  target: AuthTarget;
  issuers: UserSessionIssuer[];
  isLoading: boolean;
  isError: boolean;
  label?: string;
  /** Told the MCP sign-in chosen but not yet saved, or null when there is
   * none, so settings that still edit the saved one can say so. Pass a
   * stable function, such as a state setter. */
  onPendingChange?: (pendingIssuerId: string | null) => void;
}): JSX.Element {
  const isSupportSession = useIsSupportSession();
  const queryClient = useQueryClient();
  const [draftIssuerId, setDraftIssuerId] = useState<string | null>(null);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const currentIssuerId = target.userSessionIssuerId ?? "";
  const selectedIssuerId = isSupportSession
    ? currentIssuerId
    : (draftIssuerId ?? currentIssuerId);
  const selectedIssuer = issuers.find(
    (issuer) => issuer.id === selectedIssuerId,
  );

  // The draft ends when the server's data shows a different saved MCP
  // sign-in, which is also how a confirmed change finishes: until the
  // refetch lands, the page keeps showing the new choice as pending.
  useEffect(() => {
    setDraftIssuerId(null);
  }, [currentIssuerId]);
  // A pick that is gone from a successful refresh, or that can't be shown
  // because the list failed, can't be saved, so it is dropped.
  const draftUnavailable =
    draftIssuerId !== null &&
    !isLoading &&
    (isError || !issuers.some((issuer) => issuer.id === draftIssuerId));
  useEffect(() => {
    if (!draftUnavailable) return;
    setDraftIssuerId(null);
    // A confirmation opened for the dropped pick must not reopen for the
    // next one.
    setConfirmOpen(false);
  }, [draftUnavailable]);

  const update = useMutation({
    meta: CONFIG_WRITE_META,
    mutationFn: async (userSessionIssuerId: string) => {
      if (isSupportSession || !target.linkUserSessionIssuer) {
        throw new Error("This server can't change its MCP sign-in.");
      }
      await target.linkUserSessionIssuer(userSessionIssuerId);
    },
    // The draft is not cleared here: the server's refetched data clears it
    // (see above). Clearing it first would unlock settings that still edit
    // the old MCP sign-in while the page shows it.
    onSuccess: async () => {
      await Promise.all([
        target.invalidate(queryClient),
        invalidateAllUserSessionIssuer(queryClient, { refetchType: "all" }),
        invalidateAllUserSessionIssuers(queryClient, { refetchType: "all" }),
      ]);
      setConfirmOpen(false);
      toast.success("MCP sign-in updated");
    },
  });

  let control: JSX.Element;
  if (isLoading) {
    control = <Skeleton label="Loading MCP sign-ins" className="h-9 w-64" />;
  } else if (isError) {
    control = (
      <FieldError>
        Failed to load MCP sign-ins. Refresh the page to try again.
      </FieldError>
    );
  } else if (issuers.length === 0) {
    control = (
      <Text muted small>
        No MCP sign-in is available yet.
      </Text>
    );
  } else {
    control = (
      <div className="space-y-2">
        {/* A fixed width, so the row doesn't shift as the chosen name changes. */}
        <div className="flex items-center justify-end gap-2">
          <div className="w-full max-w-md min-w-0 [&_[data-slot=select-value]]:truncate">
            <McpSignInSelect
              triggerRef={triggerRef}
              issuers={issuers}
              ariaLabel={label}
              value={selectedIssuerId}
              onValueChange={setDraftIssuerId}
              disabled={isSupportSession || update.isPending}
            />
          </div>
          {selectedIssuer ? (
            // The MCP sign-in's settings are the organization's to read.
            <RequireScope scope={["org:read", "org:admin"]} level="section">
              <OpenProviderLink issuerId={selectedIssuer.id} />
            </RequireScope>
          ) : null}
        </div>
        {selectedIssuer ? (
          // Session length belongs to the MCP sign-in, so a server only
          // shows it; it changes on the MCP sign-in's own settings.
          <Text muted small className="block text-right">
            {sessionLifetimeSentence(selectedIssuer)}
          </Text>
        ) : null}
      </div>
    );
  }

  const dirty =
    !isSupportSession &&
    draftIssuerId !== null &&
    draftIssuerId !== currentIssuerId;
  const pendingIssuerId = dirty && !draftUnavailable ? draftIssuerId : null;
  useEffect(() => {
    onPendingChange?.(pendingIssuerId);
  }, [onPendingChange, pendingIssuerId]);
  // A pending choice is cleared when the field goes away, so nothing it
  // locked stays locked.
  useEffect(() => () => onPendingChange?.(null), [onPendingChange]);

  return (
    <AuthRow
      label={label}
      hint="Where people sign in to this server. Its settings apply to every server that uses it."
    >
      {control}
      {update.isError && !confirmOpen ? (
        <FieldError>{update.error.message}</FieldError>
      ) : null}
      <RowSave visible={dirty} className="justify-end">
        <RequireScope
          scope="mcp:write"
          resourceId={target.permissionResourceId}
          projectId={target.projectId}
          level="component"
        >
          {({ disabled }) => (
            <Button
              variant="primary"
              size="md"
              disabled={disabled || update.isPending || !draftIssuerId}
              onClick={() => {
                if (!draftIssuerId) return;
                // Every change disturbs connected clients: replacing an issuer
                // signs them out, and a first one starts requiring sign-in.
                update.reset();
                setConfirmOpen(true);
              }}
            >
              {update.isPending ? (
                <Button.LeftIcon>
                  <Spinner className="mr-0" />
                </Button.LeftIcon>
              ) : null}
              <Button.Text>{update.isPending ? "Saving" : "Save"}</Button.Text>
            </Button>
          )}
        </RequireScope>
      </RowSave>
      {selectedIssuer && dirty ? (
        <ChangeIssuerConfirmDialog
          open={confirmOpen}
          onOpenChange={setConfirmOpen}
          target={target}
          replacing={!!currentIssuerId}
          candidate={selectedIssuer}
          onConfirm={() => update.mutate(selectedIssuer.id)}
          isPending={update.isPending}
          error={update.error}
        />
      ) : null}
    </AuthRow>
  );
}

/** Opens the MCP sign-in's settings, where its session length changes. */
function OpenProviderLink({ issuerId }: { issuerId: string }): JSX.Element {
  const routes = useRoutes();
  return (
    <Button
      variant="secondary"
      size="sm"
      asChild
      aria-label="Open MCP sign-in settings"
    >
      <Link to={routes.mcpSessions.provider.settings.href(issuerId)}>
        <Button.LeftIcon>
          <Settings className="size-4" aria-hidden="true" />
        </Button.LeftIcon>
        <Button.Text>Settings</Button.Text>
      </Link>
    </Button>
  );
}
