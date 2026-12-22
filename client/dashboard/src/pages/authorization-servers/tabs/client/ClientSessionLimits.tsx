import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { DurationLimitField } from "@/components/sessions/DurationLimitField";
import {
  durationLimitUpdate,
  parseDurationLimit,
} from "@/components/sessions/durationLimit";
import { useDurationLimitDraft } from "@/components/sessions/useDurationLimitDraft";
import {
  SESSION_LIMITS_ADMIN_ONLY,
  useSessionLengthAccess,
} from "@/components/sessions/useSessionLengthAccess";
import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { Text } from "@/components/ui/Text";
import { cn } from "@/lib/utils";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import type { UpdateRemoteSessionClientForm } from "@gram/client/models/components/updateremotesessionclientform.js";
import { invalidateAllOrganizationRemoteSessionClient } from "@gram/client/react-query/organizationRemoteSessionClient.js";
import { invalidateAllOrganizationRemoteSessionClients } from "@gram/client/react-query/organizationRemoteSessionClients.js";
import { invalidateAllOrganizationRemoteSessionClientSessions } from "@gram/client/react-query/organizationRemoteSessionClientSessions.js";
import { useUpdateOrganizationRemoteSessionClientMutation } from "@gram/client/react-query/updateOrganizationRemoteSessionClient.js";
import { useQueryClient } from "@tanstack/react-query";
import { ChevronRight } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { useIdentityChainingCheck } from "./useIdentityChainingCheck";

const MANAGED_NOTE =
  "An identity provider connection manages this client, so these settings can't be changed here.";

const IDENTITY_CHAINING_NOTE =
  "Identity chaining uses this client, so these settings can't be changed while it's linked. Unlink it from identity chaining to change them.";

const IDENTITY_CHAINING_CHECK_FAILED_NOTE =
  "Couldn't check whether identity chaining uses this client, so these settings can't be changed right now.";

/**
 * When a person's connection through this Client ends on Speakeasy's side.
 * Rarely changed, so it sits under Advanced, open when a limit is set so the
 * limits in force are visible. The card stays mounted while closed, so
 * closing Advanced keeps unsaved edits and a save in flight.
 */
export function ClientSessionLimits({
  client,
  issuer,
}: {
  client: RemoteSessionClient;
  issuer: RemoteSessionIssuer | undefined;
}): JSX.Element {
  const savedInactivity = client.sessionInactivityTimeoutSeconds;
  const savedMaximum = client.sessionMaximumDurationSeconds;
  const [open, setOpen] = useState(
    Boolean(savedInactivity) || Boolean(savedMaximum),
  );

  return (
    <Collapsible open={open} onOpenChange={setOpen}>
      <CollapsibleTrigger asChild>
        <Button variant="tertiary" size="sm">
          <Button.LeftIcon>
            <ChevronRight
              aria-hidden="true"
              className={cn("size-4 transition-transform", open && "rotate-90")}
            />
          </Button.LeftIcon>
          <Button.Text>Advanced</Button.Text>
        </Button>
      </CollapsibleTrigger>
      <CollapsibleContent forceMount hidden={!open} className="pt-4">
        <ConnectionLimitsCard client={client} issuer={issuer} open={open} />
      </CollapsibleContent>
    </Collapsible>
  );
}

function ConnectionLimitsCard({
  client,
  issuer,
  open,
}: {
  client: RemoteSessionClient;
  issuer: RemoteSessionIssuer | undefined;
  /** Whether Advanced is open; the identity-chaining check waits for it. */
  open: boolean;
}): JSX.Element {
  const queryClient = useQueryClient();
  // The organization update saves these and needs org:admin for them.
  const access = useSessionLengthAccess();
  const isSupportSession = useIsSupportSession();
  const canChange = access.canChange && !isSupportSession;
  // The server refuses any update to a client a connection manages.
  const managed = Boolean(client.identityProviderConnectionId);
  // The server refuses any update to a client an active identity-chaining
  // link uses. Until a check says no link does, the form stays read-only:
  // disabled while it loads, and explained if it fails.
  const needsCheck = !managed && canChange;
  const chainingCheck = useIdentityChainingCheck(client.id, {
    enabled: open && needsCheck,
  });
  const chained = needsCheck && chainingCheck.linked;
  const checkFailed = needsCheck && chainingCheck.failed;
  const checking = needsCheck && chainingCheck.pending;
  const readOnly = managed || chained || checkFailed || !canChange;
  const disabled = readOnly || checking;
  const savedInactivity = client.sessionInactivityTimeoutSeconds;
  const savedMaximum = client.sessionMaximumDurationSeconds;
  // When the saved limits change underneath the form, each field follows
  // unless it holds an edit not yet saved.
  const inactivityDraft = useDurationLimitDraft(savedInactivity, {
    resetKey: client.id,
  });
  const maximumDraft = useDurationLimitDraft(savedMaximum, {
    resetKey: client.id,
  });
  const inactivity = inactivityDraft.draft;
  const maximum = maximumDraft.draft;

  const update = useUpdateOrganizationRemoteSessionClientMutation({
    // Never resume an old settings write from the offline mutation queue.
    networkMode: "always",
    retry: false,
    onSuccess: async () => {
      await Promise.all([
        invalidateAllOrganizationRemoteSessionClient(queryClient, {
          refetchType: "all",
        }),
        invalidateAllOrganizationRemoteSessionClients(queryClient, {
          refetchType: "all",
        }),
        // A tighter limit ends connections already past it.
        invalidateAllOrganizationRemoteSessionClientSessions(queryClient, {
          refetchType: "all",
        }),
      ]);
      toast.success("Client updated");
    },
    onError: (error) => {
      toast.error(
        error instanceof Error ? error.message : "Failed to update client",
      );
    },
  });

  const parsedInactivity = parseDurationLimit(inactivity);
  const parsedMaximum = parseDurationLimit(maximum);
  const valid = parsedInactivity.ok && parsedMaximum.ok;

  // Only what changed is sent; the server keeps any field left out.
  const form: UpdateRemoteSessionClientForm = { id: client.id };
  if (parsedInactivity.ok) {
    const next = durationLimitUpdate(savedInactivity, parsedInactivity.seconds);
    if (next !== undefined) form.sessionInactivityTimeoutSeconds = next;
  }
  if (parsedMaximum.ok) {
    const next = durationLimitUpdate(savedMaximum, parsedMaximum.seconds);
    if (next !== undefined) form.sessionMaximumDurationSeconds = next;
  }
  const dirty =
    form.sessionInactivityTimeoutSeconds !== undefined ||
    form.sessionMaximumDurationSeconds !== undefined;
  const edited = inactivityDraft.edited || maximumDraft.edited;

  const provider = issuer?.name || "the Authorization Server";
  const providerRules = issuer?.name
    ? `${issuer.name}'s own session rules`
    : "The Authorization Server's own session rules";
  let readOnlyNote: string | undefined;
  if (managed) readOnlyNote = MANAGED_NOTE;
  else if (chained) readOnlyNote = IDENTITY_CHAINING_NOTE;
  else if (checkFailed) readOnlyNote = IDENTITY_CHAINING_CHECK_FAILED_NOTE;
  else if (isSupportSession) {
    readOnlyNote = "This action is unavailable in support sessions.";
  } else if (access.resolved && !access.canChange) {
    readOnlyNote = SESSION_LIMITS_ADMIN_ONLY;
  }

  return (
    <Card>
      <Card.Header>Connection limits</Card.Header>
      <Card.Content>
        <div className="flex flex-col gap-6">
          <Alert variant="info" title={null}>
            These end a person&apos;s connection to {provider} after it goes
            unused for the inactivity timeout, or once it reaches the maximum
            session length, counted from when they connected. An ended
            connection is refused, and the person connects again.{" "}
            {providerRules} still apply and can end a connection sooner.
          </Alert>
          <DurationLimitField
            label="Inactivity timeout"
            description="How long a connection can go unused. Leave empty for no limit, or enter at least 1 hour."
            noLimitLabel="No limit"
            value={inactivity}
            onChange={inactivityDraft.setDraft}
            error={
              !disabled && !parsedInactivity.ok
                ? parsedInactivity.error
                : undefined
            }
            disabled={disabled}
          />
          <DurationLimitField
            label="Maximum session length"
            description="How long a connection can last after the person connects. Leave empty for no limit, or enter at least 1 hour."
            noLimitLabel="No limit"
            value={maximum}
            onChange={maximumDraft.setDraft}
            error={
              !disabled && !parsedMaximum.ok ? parsedMaximum.error : undefined
            }
            disabled={disabled}
          />
          <Text small muted>
            Changes apply to existing connections too.
          </Text>
          {readOnlyNote && (
            <Text small muted>
              {readOnlyNote}
            </Text>
          )}
          {checkFailed && (
            <div>
              <Button
                variant="secondary"
                size="sm"
                onClick={chainingCheck.retry}
              >
                <Button.Text>Try again</Button.Text>
              </Button>
            </div>
          )}
          {!readOnly && (
            <div className="flex items-center gap-2">
              <Button
                onClick={() => {
                  inactivityDraft.markSubmitted();
                  maximumDraft.markSubmitted();
                  update.mutate({
                    request: { updateRemoteSessionClientForm: form },
                  });
                }}
                disabled={disabled || !dirty || !valid || update.isPending}
              >
                <Button.Text>
                  {update.isPending ? "Saving…" : "Save changes"}
                </Button.Text>
              </Button>
              {edited && (
                <Button
                  variant="tertiary"
                  onClick={() => {
                    inactivityDraft.discard();
                    maximumDraft.discard();
                  }}
                  disabled={update.isPending}
                >
                  <Button.Text>Discard</Button.Text>
                </Button>
              )}
            </div>
          )}
        </div>
      </Card.Content>
    </Card>
  );
}
