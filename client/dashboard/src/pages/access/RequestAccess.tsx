import { Button } from "@/components/ui/Button";
import { Icon } from "@/components/ui/Icon";
import { Stack } from "@/components/ui/Stack";
import { useSearchParams, useNavigate } from "react-router";
import { useRequestAccessMutation } from "@gram/client/react-query/requestAccess.js";
import { RequestAccessFormScope } from "@gram/client/models/components/requestaccessform.js";
import { FullScreenPage } from "@/components/full-screen-page";
import {
  RequestAccessDialog,
  type AccessRequestDraft,
} from "@/components/request-access-dialog";
import { useFeatureFlag } from "@/hooks/useFeatureFlag";
import { FEATURE_FLAGS } from "@/lib/featureFlags";
import { useScopeCatalogue } from "@/hooks/useScopeCatalogue";
import { requestedDurationFields } from "./requestedDuration";
import { scopeLabel } from "./scopeCatalogue";
import React, { useState } from "react";

/**
 * Page for requesting access to a scope. This page is reached via a URL
 * like /request-access?scope=mcp:connect&resource_id=<id>&resource_name=<name>
 *
 * It allows users to send an email request to organization admins.
 */
export default function RequestAccess(): React.JSX.Element {
  const [searchParams] = useSearchParams();
  // A link to different access starts the page afresh: its dialog opens
  // again and nothing about the previous request carries over.
  return (
    <RequestAccessPage
      key={`${searchParams.get("scope") ?? ""}|${searchParams.get("resource_id") ?? ""}`}
    />
  );
}

function RequestAccessPage(): React.JSX.Element {
  const [searchParams] = useSearchParams();
  const navigate = useNavigate();

  const scope = searchParams.get("scope");
  const resourceId = searchParams.get("resource_id") || undefined;
  const resourceName = searchParams.get("resource_name") || undefined;

  const [requestState, setRequestState] = useState<
    "idle" | "sending" | "sent" | "recorded" | "no-admin" | "error"
  >("idle");

  const requestAccessMutation = useRequestAccessMutation();
  // How long the requester needs the access, kept only on stored requests,
  // which the access requests rollout turns on.
  const accessRequestsOn =
    useFeatureFlag(FEATURE_FLAGS.accessRequests).status === "enabled";
  // While requests are stored, the request is made in a dialog that asks how
  // long the access is needed and why. A link from Slack, an email or the
  // device agent opens it straight away.
  const [dialogOpen, setDialogOpen] = useState(true);
  // Only scopes that can be given temporarily can be stored as a request. A
  // scope the catalogue does not describe (it may not load for this member)
  // is offered, and the server refuses it if it cannot be given temporarily.
  const { catalogue } = useScopeCatalogue();
  const temporaryGrantable =
    catalogue.get(scope ?? "")?.temporaryGrantable !== false;
  const askInDialog = accessRequestsOn && temporaryGrantable;
  // While requests are stored, a scope that cannot be given temporarily is
  // refused by the server, so the page says so instead of offering to send.
  const notRequestable = accessRequestsOn && !temporaryGrantable;

  // Validate that scope is a valid requestable scope
  const validScopes = Object.values(RequestAccessFormScope);
  const isValidScope =
    scope && validScopes.includes(scope as RequestAccessFormScope);

  const handleRequestAccess = async (draft?: AccessRequestDraft) => {
    if (!isValidScope) return;

    setRequestState("sending");
    try {
      const result = await requestAccessMutation.mutateAsync({
        request: {
          requestAccessForm: {
            scope: scope as RequestAccessFormScope,
            resourceId,
            resourceName,
            ...(draft
              ? {
                  ...requestedDurationFields(draft.duration, new Date()),
                  message: draft.message || undefined,
                }
              : {}),
          },
        },
      });
      if (result.sentToCount > 0) {
        setRequestState("sent");
      } else if (result.request !== undefined) {
        setRequestState("recorded");
      } else {
        setRequestState("no-admin");
      }
    } catch {
      setRequestState("error");
    }
  };

  const requestConfirmed =
    requestState === "sent" || requestState === "recorded";

  const handleGoBack = (): void => {
    void navigate(-1);
  };

  return (
    <FullScreenPage contentClassName="max-w-md">
      <div className="flex w-full flex-col items-center gap-4 text-center">
        <h1 className="text-display-sm font-thin">Request Access</h1>

        {!isValidScope ? (
          <div className="flex flex-col items-center gap-4">
            <p className="text-muted-foreground text-sm">
              Invalid or missing scope parameter. Please use a valid access
              request link.
            </p>
            <Button variant="secondary" size="sm" onClick={handleGoBack}>
              Go Back
            </Button>
          </div>
        ) : (
          <>
            <p className="text-muted-foreground text-sm">
              You don&apos;t have the required permission to access this
              resource.
              {!notRequestable &&
                " Click the button below to send a request to your organization administrators."}
            </p>

            {/* Scope info */}
            <div className="bg-muted/25 w-full border px-4 py-3">
              <Stack gap={2}>
                <div className="flex items-center justify-between text-sm">
                  <span className="text-muted-foreground">
                    Requested scope:
                  </span>
                  <span className="font-mono text-xs">{scope}</span>
                </div>
                {resourceName && (
                  <div className="flex items-center justify-between text-sm">
                    <span className="text-muted-foreground">Resource:</span>
                    <span>{resourceName}</span>
                  </div>
                )}
              </Stack>
            </div>

            {notRequestable && (
              <p className="text-muted-foreground text-sm">
                This access can&apos;t be requested here. Ask an organization
                administrator to give it to you.
              </p>
            )}

            {askInDialog && (
              <RequestAccessDialog
                key={`${scope ?? ""}|${resourceId ?? ""}`}
                open={dialogOpen && !requestConfirmed}
                onOpenChange={setDialogOpen}
                permissions={[scopeLabel(catalogue, scope ?? "")]}
                resourceName={resourceName}
                askDuration
                sending={requestAccessMutation.isPending}
                onSubmit={(draft) => {
                  void handleRequestAccess(draft).finally(() =>
                    setDialogOpen(false),
                  );
                }}
              />
            )}

            {/* Request button */}
            {requestState === "idle" && !notRequestable && (
              <Button
                variant="primary"
                onClick={() =>
                  askInDialog ? setDialogOpen(true) : void handleRequestAccess()
                }
                disabled={requestAccessMutation.isPending}
              >
                {requestAccessMutation.isPending
                  ? "Sending..."
                  : askInDialog
                    ? "Request access"
                    : "Send request"}
              </Button>
            )}

            {requestState === "sending" && (
              <p className="text-muted-foreground text-sm">
                Sending request...
              </p>
            )}

            {requestConfirmed && (
              <div className="flex w-full flex-col items-center gap-3">
                <div className="flex flex-col items-center gap-1">
                  <div className="text-default-success flex items-center gap-1.5 text-sm font-medium">
                    <Icon name="check" className="size-4" />
                    {requestState === "sent"
                      ? "Request sent successfully"
                      : "Request recorded"}
                  </div>
                  {requestState === "sent" && (
                    <p className="text-muted-foreground text-xs">
                      Your organization administrators have been notified. They
                      will review your request and grant access if appropriate.
                    </p>
                  )}
                </div>
                <Button variant="secondary" size="sm" onClick={handleGoBack}>
                  Go Back
                </Button>
              </div>
            )}

            {requestState === "no-admin" && (
              <div className="flex flex-col items-center gap-3">
                <p className="text-destructive text-sm">
                  No organization administrator could be notified. Contact an
                  administrator directly to request access.
                </p>
                <Button variant="tertiary" size="sm" onClick={handleGoBack}>
                  Go Back
                </Button>
              </div>
            )}

            {requestState === "error" && (
              <div className="flex flex-col items-center gap-3">
                <p className="text-destructive text-sm">
                  Failed to send request. Please try again.
                </p>
                <Stack direction="horizontal" gap={2}>
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => setRequestState("idle")}
                  >
                    Retry
                  </Button>
                  <Button variant="tertiary" size="sm" onClick={handleGoBack}>
                    Go Back
                  </Button>
                </Stack>
              </div>
            )}
          </>
        )}
      </div>
    </FullScreenPage>
  );
}
