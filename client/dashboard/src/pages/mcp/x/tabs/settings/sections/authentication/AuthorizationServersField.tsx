import type { ServerClientAssociation } from "@gram/client/models/components/serverclientassociation.js";
import { FieldError } from "@/components/ui/Field";
import { RequireScope } from "@/components/require-scope";
import { Text } from "@/components/ui/Text";
import { Skeleton } from "@/components/ui/Skeleton";
import { remoteSessionScopeTier } from "@/lib/sources";
import {
  IssuerLink,
  IssuerLogo,
  ScopeBadge,
} from "@/lib/authorization-servers";
import { issuerDisplayName } from "@/pages/authorization-servers/issuerDisplay";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import { Button } from "@/components/ui/Button";
import { Plus, Trash2 } from "lucide-react";
import type { ReactNode } from "react";
import { AuthRow, ExplainerDialog } from "./AuthRow";

/** Anchors the Authorization servers row, where a gateway links a member's sign-in. */
export const AUTHORIZATION_SERVERS_FIELD_ID = "authorization-servers";

export function AuthorizationServersField({
  associatedIssuers,
  associations,
  isLoading,
  isError = false,
  allowAdditionalProviders,
  projectId,
  onAdd,
  onEdit,
  onDelete,
  readOnly = false,
}: {
  associatedIssuers: RemoteSessionIssuer[];
  associations?: readonly ServerClientAssociation[] | undefined;
  isLoading: boolean;
  /** An attached provider failed to load. Never rendered as the empty state,
   * which would tell the user nothing is connected; providers that did load
   * keep their rows. */
  isError?: boolean;
  /** Gateways bind a provider per member; remote/tunneled servers have one
   * upstream, so only their empty state may offer an attach. */
  allowAdditionalProviders: boolean;
  /** Scopes the mcp:write gates to the target's own project. */
  projectId: string;
  onAdd?: () => void;
  onEdit?: (
    issuer: RemoteSessionIssuer,
    association?: ServerClientAssociation,
  ) => void;
  onDelete: (
    issuer: RemoteSessionIssuer,
    association?: ServerClientAssociation,
  ) => void;
  readOnly?: boolean;
}): JSX.Element {
  const addButton = onAdd && (
    <RequireScope scope="mcp:write" resourceId={projectId} level="component">
      <Button variant="secondary" size="md" onClick={onAdd}>
        <Button.LeftIcon>
          <Plus className="size-4" />
        </Button.LeftIcon>
        <Button.Text>Add authorization server</Button.Text>
      </Button>
    </RequireScope>
  );

  const loadError = (
    <FieldError>
      Failed to load the authorization servers. Refresh the page to try again.
    </FieldError>
  );

  let providerControls: ReactNode;
  if (isLoading) {
    providerControls = (
      <Skeleton label="Loading authorization servers" className="h-9 w-48" />
    );
  } else if (associatedIssuers.length === 0 && isError) {
    providerControls = loadError;
  } else if (associatedIssuers.length === 0) {
    // The button is the empty state: "None yet." beside it says nothing the
    // absent list does not already say.
    providerControls =
      readOnly || !onAdd ? (
        <Text muted small>
          No authorization servers.
        </Text>
      ) : (
        addButton
      );
  } else {
    providerControls = (
      <div className="space-y-3">
        {associatedIssuers.map((issuer) => {
          const matches =
            associations?.filter(
              (association) => association.remoteSessionIssuerId === issuer.id,
            ) ?? [];
          const only = matches.length === 1 ? matches[0] : undefined;
          return (
            <AuthorizationServerRow
              key={issuer.id}
              issuer={issuer}
              projectId={projectId}
              onEdit={onEdit ? () => onEdit(issuer, only) : undefined}
              onDelete={() => onDelete(issuer, only)}
              readOnly={readOnly}
              repair={matches.length > 1 ? matches : undefined}
              onUnlink={(association) => onDelete(issuer, association)}
            />
          );
        })}
        {isError && loadError}
        {allowAdditionalProviders && !readOnly && addButton}
      </div>
    );
  }

  return (
    <AuthRow
      id={AUTHORIZATION_SERVERS_FIELD_ID}
      label="Authorization Servers"
      hint={
        <>
          Where each user signs in to the resource behind this server. Speakeasy
          keeps their token and sends it with their requests.
          <ExplainerDialog title="Authorization Servers">
            <Text muted small className="block">
              An Authorization Server issues the OAuth tokens that let this
              server act for each user in the resource behind it — their Linear
              workspace, their Ashby account. Each user signs in there once, and
              Speakeasy keeps that authorization alongside their session.
            </Text>
            <Text muted small className="block">
              That service decides what each person may do, so every user acts
              with their own permissions, not a shared credential.
            </Text>
          </ExplainerDialog>
        </>
      }
    >
      {providerControls}
    </AuthRow>
  );
}

function AuthorizationServerRow({
  issuer,
  onEdit,
  onDelete,
  projectId,
  readOnly,
  repair,
  onUnlink,
}: {
  issuer: RemoteSessionIssuer;
  projectId: string;
  readOnly: boolean;
  onEdit?: () => void;
  onDelete: () => void;
  repair?: ServerClientAssociation[] | undefined;
  onUnlink?: (association: ServerClientAssociation) => void;
}) {
  // Editing rewrites the issuer's own metadata, which only the owning tenant can
  // do. Organization-level and platform issuers are managed on their own admin
  // surfaces (and the project-scoped update endpoint rejects them), so offer Edit
  // only for a project-owned issuer. Delete stays available for every tier: it
  // detaches the tenant's own client, never the shared issuer.
  const canEdit = remoteSessionScopeTier(issuer) === "project";

  return (
    <div className="border p-3">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center">
        <IssuerLogo
          logoAssetId={issuer.logoAssetId}
          // The name IssuerLink shows beside it.
          name={issuerDisplayName(issuer)}
          size="md"
        />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2">
            <Text small className="truncate font-medium">
              <IssuerLink issuer={issuer} />
            </Text>
            <ScopeBadge
              projectId={issuer.projectId}
              organizationId={issuer.organizationId}
            />
          </div>
          <Text muted mono variant="small" className="break-all">
            {issuer.issuer}
          </Text>
        </div>
        {!readOnly && !repair ? (
          <RequireScope
            scope="mcp:write"
            resourceId={projectId}
            level="component"
          >
            <div className="flex shrink-0 items-center gap-2">
              {canEdit && onEdit && (
                <Button size="md" variant="secondary" onClick={onEdit}>
                  <Button.Text>Edit</Button.Text>
                </Button>
              )}
              <Button
                size="md"
                variant="destructive-secondary"
                onClick={onDelete}
              >
                <Button.LeftIcon>
                  <Trash2 className="size-4" />
                </Button.LeftIcon>
                <Button.Text>Remove</Button.Text>
              </Button>
            </div>
          </RequireScope>
        ) : null}
      </div>
      {repair && (
        <div className="mt-3 space-y-2">
          <FieldError>
            This authorization server has multiple registrations on this MCP
            server. Unlink the extra registrations before editing it.
          </FieldError>
          {repair.map((association) => (
            <div
              key={association.remoteSessionClientId}
              className="flex flex-wrap items-center justify-between gap-2"
            >
              <Text small mono className="break-all">
                {association.clientId} · {association.remoteSessionClientId}
              </Text>
              {!readOnly && (
                <RequireScope
                  scope="mcp:write"
                  resourceId={projectId}
                  level="component"
                >
                  <Button
                    size="md"
                    variant="destructive-secondary"
                    aria-label={`Unlink registration ${association.clientId} (${association.remoteSessionClientId})`}
                    onClick={() => onUnlink?.(association)}
                  >
                    <Button.Text>Unlink</Button.Text>
                  </Button>
                </RequireScope>
              )}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
