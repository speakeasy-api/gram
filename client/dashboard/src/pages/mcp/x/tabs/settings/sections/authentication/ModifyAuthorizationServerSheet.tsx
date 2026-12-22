import { narrowTokenEndpointAuthMethod } from "./issuerFormUtils";
import { isKnownEnumValue } from "@/lib/enum";
import { AssetImageUploadField } from "@/components/asset-image-upload-field";
import { Input } from "@/components/ui/Input";
import { Label } from "@/components/ui/Label";
import {
  Sheet,
  SheetContent,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Text } from "@/components/ui/Text";
import { Skeleton } from "@/components/ui/Skeleton";
import { useSdkClient } from "@/contexts/Sdk";
import { useRBAC } from "@/hooks/useRBAC";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import type { ServerClientAssociation } from "@gram/client/models/components/serverclientassociation.js";
import { buildServerClientAssociationsQuery } from "@gram/client/react-query/serverClientAssociations.js";
import {
  invalidateAllRemoteSessionClient,
  useRemoteSessionClient,
} from "@gram/client/react-query/remoteSessionClient.js";
import type { CreateRemoteSessionClientFormTokenEndpointAuthMethod } from "@gram/client/models/components/createremotesessionclientform.js";
import {
  UpdateRemoteSessionClientFormTokenEndpointAuthAudienceFormat,
  type UpdateRemoteSessionClientFormTokenEndpointAuthAudienceFormat as AuthAudienceFormat,
} from "@gram/client/models/components/updateremotesessionclientform.js";
import { invalidateAllGetMcpServer } from "@gram/client/react-query/getMcpServer.js";
import {
  invalidateAllMcpServers,
  useMcpServers,
} from "@gram/client/react-query/mcpServers.js";
import { invalidateAllOrganizationRemoteSessionClient } from "@gram/client/react-query/organizationRemoteSessionClient.js";
import { invalidateAllOrganizationRemoteSessionClients } from "@gram/client/react-query/organizationRemoteSessionClients.js";
import { invalidateAllRemoteSessionClients } from "@gram/client/react-query/remoteSessionClients.js";
import { invalidateAllRemoteSessionIssuer } from "@gram/client/react-query/remoteSessionIssuer.js";
import { invalidateAllRemoteSessionIssuers } from "@gram/client/react-query/remoteSessionIssuers.js";
import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Stack } from "@/components/ui/Stack";
import { useMutation, useQueries, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { LegacyCallbackAlert } from "@/pages/authorization-servers/clientAlerts";
import {
  ClientAssertionAudienceField,
  ClientCredentialsFields,
  EndpointsFields,
  IssuerUrlField,
  OverridesFields,
} from "./IssuerFormFields";
import {
  clientSecretUpdateValue,
  isPrivateKeyJwtAuthMethod,
  parseScopes,
} from "./issuerFormUtils";
import { useIssuerStaticHeaders } from "@/pages/authorization-servers/IssuerStaticHeaders";
import {
  useAutomaticIssuerDiscovery,
  useIssuerDiscovery,
} from "./useIssuerDiscovery";
import { IssuerDuplicateWarning } from "./IssuerDuplicateWarning";
import { useIssuerDuplicatePreflight } from "./useIssuerDuplicatePreflight";
import { CONFIG_WRITE_META } from "@/lib/config-write";

export function ModifyAuthorizationServerSheet({
  signInChoice,
  open,
  onOpenChange,
  mcpServerId,
  issuer,
  association,
}: {
  signInChoice?: {
    trigger: React.RefObject<HTMLButtonElement | null>;
    resourceId: string;
    projectId: string;
  };
  open: boolean;
  onOpenChange: (open: boolean) => void;
  mcpServerId: string;
  issuer: RemoteSessionIssuer;
  association: ServerClientAssociation;
}): JSX.Element {
  const focusSignIn = useRef(false);
  const { hasAnyScope } = useRBAC();
  const client = useSdkClient();
  const { data: primaryClient, isLoading: isLoadingClient } =
    useRemoteSessionClient(
      { id: association.remoteSessionClientId },
      undefined,
      { enabled: open, throwOnError: false },
    );
  const serversQuery = useMcpServers(undefined, undefined, {
    enabled: open,
    throwOnError: false,
  });
  const otherServers = open
    ? (serversQuery.data?.mcpServers ?? []).filter(
        (server) => server.id !== mcpServerId,
      )
    : [];
  // There is no batch association read for project registrations. Read only
  // on Modify, in parallel, using the same SDK cache as the settings rows.
  const associations = useQueries({
    queries: otherServers.map(({ id }) => ({
      ...buildServerClientAssociationsQuery(client, { mcpServerId: id }),
      throwOnError: false,
    })),
  });
  const issuerServers = otherServers.filter((_, index) =>
    associations[index]?.data?.associations.some(
      (item) => item.remoteSessionIssuerId === issuer.id,
    ),
  );
  const clientServers = otherServers.filter((_, index) =>
    associations[index]?.data?.associations.some(
      (item) =>
        item.remoteSessionClientId === association.remoteSessionClientId,
    ),
  );
  const impactPending =
    serversQuery.isPending ||
    serversQuery.isFetching ||
    associations.some((query) => query.isPending || query.isFetching);
  const impactUnavailable =
    serversQuery.isError || associations.some((query) => query.isError);

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        side="right"
        onCloseAutoFocus={(event) => {
          if (!focusSignIn.current) return;
          focusSignIn.current = false;
          const trigger = signInChoice?.trigger.current;
          if (!trigger || trigger.disabled) return;
          event.preventDefault();
          trigger.focus();
        }}
        className="flex w-[560px] flex-col sm:max-w-[560px]"
      >
        <SheetHeader className="px-6 pt-6 pb-0">
          <SheetTitle className="text-lg font-semibold">
            Modify Authorization Server
          </SheetTitle>
        </SheetHeader>

        {open && (
          <ModifyAuthorizationServerSheetBody
            key={issuer.id}
            issuer={issuer}
            primaryClient={primaryClient}
            isLoadingClient={isLoadingClient}
            issuerServers={issuerServers}
            clientServers={clientServers}
            registrationCount={association.serverCount}
            impactPending={impactPending}
            impactUnavailable={impactUnavailable}
            onChooseSignIn={
              signInChoice &&
              hasAnyScope(
                ["mcp:write"],
                signInChoice.resourceId,
                signInChoice.projectId,
              )
                ? () => {
                    focusSignIn.current = true;
                    onOpenChange(false);
                  }
                : undefined
            }
            onClose={() => onOpenChange(false)}
          />
        )}
      </SheetContent>
    </Sheet>
  );
}

function ModifyAuthorizationServerSheetBody({
  issuer,
  primaryClient,
  isLoadingClient,
  issuerServers,
  clientServers,
  registrationCount,
  impactPending,
  impactUnavailable,
  onChooseSignIn,
  onClose,
}: {
  issuer: RemoteSessionIssuer;
  primaryClient: RemoteSessionClient | undefined;
  isLoadingClient: boolean;
  issuerServers: { id: string; name?: string | undefined }[];
  clientServers: { id: string; name?: string | undefined }[];
  registrationCount: number;
  impactPending: boolean;
  impactUnavailable: boolean;
  onChooseSignIn?: () => void;
  onClose: () => void;
}) {
  const client = useSdkClient();
  const queryClient = useQueryClient();

  // Migrating saves on its own, independent of the form below, the way the
  // client detail page does it. The project update endpoint requires
  // project:write, so the button hides without it.
  const { hasAnyScope } = useRBAC();
  const migrate = useMutation({
    meta: CONFIG_WRITE_META,
    mutationFn: async (clientId: string) => {
      await client.remoteSessionClients.update({
        updateRemoteSessionClientForm: {
          id: clientId,
          legacyCallbackUrl: false,
        },
      });
    },
    onSuccess: async () => {
      // The client detail page reads the organization-scoped queries, so
      // refresh those as well as this project's registration and list.
      await Promise.all([
        invalidateAllRemoteSessionClient(queryClient, { refetchType: "all" }),
        invalidateAllRemoteSessionClients(queryClient, { refetchType: "all" }),
        invalidateAllOrganizationRemoteSessionClient(queryClient, {
          refetchType: "all",
        }),
        invalidateAllOrganizationRemoteSessionClients(queryClient, {
          refetchType: "all",
        }),
      ]);
      toast.success("Client migrated to the new callback URL");
    },
    onError: (error) => {
      toast.error(
        error instanceof Error ? error.message : "Failed to migrate client",
      );
    },
  });

  // Issuer URL + endpoints + discovery state come from the shared hook. The
  // loaded record seeds the snapshot so the URL-change reset behaves the same way
  // the Attach sheet does, just with saved data as the baseline.
  const discovery = useIssuerDiscovery({
    issuerUrl: issuer.issuer,
    authorizationEndpoint: issuer.authorizationEndpoint ?? "",
    tokenEndpoint: issuer.tokenEndpoint ?? "",
    registrationEndpoint: issuer.registrationEndpoint ?? "",
    jwksUri: issuer.jwksUri ?? "",
    scopesSupported: issuer.scopesSupported ?? [],
    grantTypesSupported: issuer.grantTypesSupported ?? [],
    authorizationGrantProfilesSupported:
      issuer.authorizationGrantProfilesSupported ?? [],
    responseTypesSupported: issuer.responseTypesSupported ?? [],
    tokenEndpointAuthMethodsSupported:
      issuer.tokenEndpointAuthMethodsSupported ?? [],
    // No `?? []`: null means the saved record never captured the field, and
    // the seeded snapshot must round-trip it as null so saving the sheet does
    // not record "the issuer advertises no PKCE methods".
    codeChallengeMethodsSupported: issuer.codeChallengeMethodsSupported ?? null,
    clientIdMetadataDocumentSupported: issuer.clientIdMetadataDocumentSupported,
    revocationEndpoint: issuer.revocationEndpoint ?? "",
    serviceDocumentation: issuer.serviceDocumentation ?? "",
    opPolicyUri: issuer.opPolicyUri ?? "",
    opTosUri: issuer.opTosUri ?? "",
    userinfoEndpoint: issuer.userinfoEndpoint ?? "",
    introspectionEndpoint: issuer.introspectionEndpoint ?? "",
    introspectionEndpointAuthMethodsSupported:
      issuer.introspectionEndpointAuthMethodsSupported ?? null,
    idTokenSigningAlgValuesSupported:
      issuer.idTokenSigningAlgValuesSupported ?? null,
    claimsSupported: issuer.claimsSupported ?? null,
    backchannelLogoutSupported: issuer.backchannelLogoutSupported ?? null,
    authorizationResponseIssParameterSupported:
      issuer.authorizationResponseIssParameterSupported ?? null,
  });
  const {
    issuerUrl,
    setIssuerUrl,
    authorizationEndpoint,
    tokenEndpoint,
    registrationEndpoint,
    jwksUri,
    setAuthorizationEndpoint,
    setTokenEndpoint,
    setRegistrationEndpoint,
    setJwksUri,
    discoveredSnapshot,
    clearDiscoverError,
    resetEndpointState,
  } = discovery;

  // Editable display name, seeded from the saved record. The body remounts on
  // each open (the `{open && <Body />}` pattern), so seeding from props here is
  // fresh per open. Submitting an empty string clears the name to NULL on the
  // backend.
  const [name, setName] = useState(issuer.name ?? "");

  // Editable logo, seeded from the saved record like name. The update always
  // sends this field, and "" is the explicit "clear to NULL" sentinel, so the
  // seed keeps an unrelated save from wiping the stored logo.
  const [logoAssetId, setLogoAssetId] = useState(issuer.logoAssetId ?? "");
  // Save is held while a logo upload is in flight: submitting mid-upload
  // would persist the pre-upload value and silently drop the picked logo.
  const [logoUploading, setLogoUploading] = useState(false);

  // Repointing a provider can duplicate an existing one just as creating it
  // can, so the same preflight runs here. Gated on the URL having diverged from
  // what is saved: while they match, the only record it could report is this
  // one. excludeId covers the remaining case, a normalization-equivalent edit
  // (a trailing slash on your own URL) that the shared candidate set still
  // matches.
  const [settledIssuerUrl, setSettledIssuerUrl] = useState(issuer.issuer);
  const { matches: duplicateMatches } = useIssuerDuplicatePreflight({
    issuerUrl: settledIssuerUrl,
    scope: "project",
    // No `open` gate: this body only mounts while the sheet is open, so closing
    // it unmounts the query rather than leaving it live.
    enabled: settledIssuerUrl.trim() !== issuer.issuer,
    excludeId: issuer.id,
  });

  // Client-side form state. clientId is informational only — the API has no
  // rotate path, so it stays read-only. clientSecret starts blank; a typed
  // value rotates the secret for secret-based auth, blank means "leave unchanged".
  const [clientSecret, setClientSecret] = useState("");
  const [tokenEndpointAuthMethod, setTokenEndpointAuthMethod] = useState<
    CreateRemoteSessionClientFormTokenEndpointAuthMethod | ""
  >("");
  const [authAudienceFormat, setAuthAudienceFormat] = useState<
    AuthAudienceFormat | undefined
  >();
  const [scopeOverride, setScopeOverride] = useState("");
  const [audienceOverride, setAudienceOverride] = useState("");

  const handleTokenEndpointAuthMethodChange = (
    method: CreateRemoteSessionClientFormTokenEndpointAuthMethod | "",
  ) => {
    setTokenEndpointAuthMethod(method);
    if (isPrivateKeyJwtAuthMethod(method)) setClientSecret("");
  };

  // Discovery can replace metadata even if the visible URLs stay the same.
  const issuerDraft = {
    name: name.trim(),
    logoAssetId,
    issuerUrl: issuerUrl.trim(),
    authorizationEndpoint: authorizationEndpoint.trim(),
    tokenEndpoint: tokenEndpoint.trim(),
    registrationEndpoint: registrationEndpoint.trim(),
    jwksUri: jwksUri.trim(),
    discoveredSnapshot,
  };
  const [savedIssuer, setSavedIssuer] = useState(issuerDraft);
  const canEditHeaders = !!issuer.projectId && !issuer.tunneledMcpServerId;
  const [savedHeaderNames, setSavedHeaderNames] = useState(
    issuer.staticHeaderNames,
  );
  const headers = useIssuerStaticHeaders({
    savedNames: savedHeaderNames,
    savedUrl: savedIssuer.issuerUrl,
    issuerUrl,
    onEdit: discovery.invalidateHeaderDiscovery,
  });
  const endpoints = useAutomaticIssuerDiscovery(discovery, {
    enabled: true,
    headers: canEditHeaders ? headers.value : undefined,
    headersValid: !canEditHeaders || headers.valid,
    saved: {
      issuerUrl: savedIssuer.issuerUrl,
      endpointsFromMetadata: issuer.endpointsFromMetadata,
      metadataLastError: issuer.metadataLastError,
    },
  });
  const issuerChanged =
    (canEditHeaders && headers.changed) ||
    (Object.keys(issuerDraft) as (keyof typeof issuerDraft)[]).some(
      (key) =>
        (key !== "discoveredSnapshot" || discoveredSnapshot !== null) &&
        issuerDraft[key] !== savedIssuer[key],
    );
  // Name and logo edits don't change how the issuer is reached.
  const connectionChanged =
    issuerChanged &&
    ((canEditHeaders && headers.changed) ||
      issuerDraft.issuerUrl !== savedIssuer.issuerUrl ||
      issuerDraft.authorizationEndpoint !== savedIssuer.authorizationEndpoint ||
      issuerDraft.tokenEndpoint !== savedIssuer.tokenEndpoint ||
      issuerDraft.registrationEndpoint !== savedIssuer.registrationEndpoint ||
      issuerDraft.jwksUri !== savedIssuer.jwksUri);
  const clientOnly =
    !issuerChanged &&
    !!primaryClient &&
    (!!clientSecret ||
      tokenEndpointAuthMethod !==
        (primaryClient.tokenEndpointAuthMethod ?? "") ||
      (authAudienceFormat !== undefined &&
        authAudienceFormat !== primaryClient.tokenEndpointAuthAudienceFormat) ||
      scopeOverride !== (primaryClient.scope ?? []).join(", ") ||
      audienceOverride !== (primaryClient.audience ?? ""));
  const affectedMcpServers = clientOnly ? clientServers : issuerServers;
  const sharedServerCount = Math.max(
    affectedMcpServers.length,
    registrationCount - 1,
  );
  const [impactTimedOut, setImpactTimedOut] = useState(false);
  useEffect(() => {
    if (!impactPending) {
      setImpactTimedOut(false);
      return;
    }
    const timeout = window.setTimeout(() => setImpactTimedOut(true), 10000);
    return () => window.clearTimeout(timeout);
  }, [impactPending]);
  const checking = impactPending && !impactTimedOut;
  const incomplete = impactUnavailable || impactTimedOut;
  const [issuerSaved, setIssuerSaved] = useState(false);

  const modifyMutation = useMutation({
    meta: CONFIG_WRITE_META,
    mutationFn: async () => {
      if (!primaryClient) {
        throw new Error("No primary client to update.");
      }
      const parsedScopes = parseScopes(scopeOverride);
      const trimmedAudience = audienceOverride.trim();

      // Update the remote_session_issuer. The backend now reads an explicit
      // empty string on the four nullable endpoint fields as "clear to
      // NULL"; an omitted field keeps the existing value. Send the trimmed
      // input directly (including "") so blanking out a field in the UI
      // actually clears the saved record — especially registration_endpoint,
      // which is the signal Speakeasy uses for "DCR is supported on this issuer".
      if (issuerChanged) {
        const updated = await client.remoteSessionIssuers.update({
          updateIssuerRequestBody: {
            staticHeaders: canEditHeaders ? headers.value : undefined,
            id: issuer.id,
            issuer: issuerUrl.trim(),
            // Empty string clears the saved display name to NULL, same three-state
            // semantics the backend applies to the nullable endpoint fields.
            name: name.trim(),
            // Same three-state semantics: "" clears the saved logo to NULL.
            logoAssetId,
            authorizationEndpoint: authorizationEndpoint.trim(),
            tokenEndpoint: tokenEndpoint.trim(),
            registrationEndpoint: registrationEndpoint.trim(),
            jwksUri: jwksUri.trim(),
            scopesSupported: discoveredSnapshot?.scopesSupported,
            grantTypesSupported: discoveredSnapshot?.grantTypesSupported,
            // A header edit also invalidates discovery. Only clear persisted
            // profiles when changing issuers without discovering the new one.
            authorizationGrantProfilesSupported:
              discoveredSnapshot?.authorizationGrantProfilesSupported ??
              (issuerUrl.trim() === savedIssuer.issuerUrl ? undefined : []),
            responseTypesSupported: discoveredSnapshot?.responseTypesSupported,
            tokenEndpointAuthMethodsSupported:
              discoveredSnapshot?.tokenEndpointAuthMethodsSupported,
            // Null (never captured) goes out as undefined so the server keeps
            // NULL; a fresh discovery snapshot is never null and overwrites.
            codeChallengeMethodsSupported:
              discoveredSnapshot?.codeChallengeMethodsSupported ?? undefined,
            // undefined when no snapshot — the server COALESCEs to keep the
            // stored CIMD-support value; a fresh discovery overwrites it.
            clientIdMetadataDocumentSupported:
              discoveredSnapshot?.clientIdMetadataDocumentSupported,
            // Discovery-only, no form inputs. The snapshot is seeded from the saved
            // record, so absent a fresh discovery these round-trip unchanged; a
            // fresh one overwrites them, and "" clears a URL the issuer dropped.
            revocationEndpoint: discoveredSnapshot?.revocationEndpoint,
            serviceDocumentation: discoveredSnapshot?.serviceDocumentation,
            opPolicyUri: discoveredSnapshot?.opPolicyUri,
            opTosUri: discoveredSnapshot?.opTosUri,
            // Endpoints verbatim ("" clears a dropped URL); null seeded = keep.
            userinfoEndpoint: discoveredSnapshot?.userinfoEndpoint,
            introspectionEndpoint: discoveredSnapshot?.introspectionEndpoint,
            introspectionEndpointAuthMethodsSupported:
              discoveredSnapshot?.introspectionEndpointAuthMethodsSupported ??
              undefined,
            idTokenSigningAlgValuesSupported:
              discoveredSnapshot?.idTokenSigningAlgValuesSupported ?? undefined,
            claimsSupported: discoveredSnapshot?.claimsSupported ?? undefined,
            backchannelLogoutSupported:
              discoveredSnapshot?.backchannelLogoutSupported ?? undefined,
            authorizationResponseIssParameterSupported:
              discoveredSnapshot?.authorizationResponseIssParameterSupported ??
              undefined,
          },
        });

        setSavedHeaderNames(updated.staticHeaderNames);
        headers.reset();
        setSavedIssuer(issuerDraft);
        setIssuerSaved(true);
        // Re-read the metadata with what was just saved. A failure is recorded
        // on the issuer, which shows it. Refetch even if the client write
        // fails, but never hold that write behind either.
        const reread = connectionChanged
          ? client.remoteSessionIssuers.refreshMetadata({
              riskIDRequestBody: { id: issuer.id },
            })
          : Promise.resolve();
        void Promise.allSettled([reread]).then(() =>
          Promise.allSettled([
            invalidateAllRemoteSessionIssuers(queryClient, {
              refetchType: "all",
            }),
            invalidateAllRemoteSessionIssuer(queryClient, {
              refetchType: "all",
            }),
          ]),
        );
      }

      // Update the remote_session_client overrides. Omit clientSecret when
      // private_key_jwt is selected or the input is blank; both keep the
      // stored secret in place.
      await client.remoteSessionClients.update({
        updateRemoteSessionClientForm: {
          id: primaryClient.id,
          clientSecret: clientSecretUpdateValue(
            tokenEndpointAuthMethod,
            clientSecret,
          ),
          tokenEndpointAuthMethod: tokenEndpointAuthMethod || undefined,
          tokenEndpointAuthAudienceFormat: isPrivateKeyJwtAuthMethod(
            tokenEndpointAuthMethod,
          )
            ? authAudienceFormat
            : undefined,
          // Backend update uses COALESCE — omitting (undefined) keeps the
          // stored value, sending an empty array would clear it. Mirror the
          // audience handling here: only send when non-empty so the Modify
          // UI never silently wipes existing overrides. Clearing today
          // requires the operator to detach + re-attach the identity
          // provider with new settings.
          scope: parsedScopes.length > 0 ? parsedScopes : undefined,
          audience: trimmedAudience || undefined,
        },
      });
    },
    onSuccess: async () => {
      await Promise.all([
        invalidateAllRemoteSessionClient(queryClient, { refetchType: "all" }),
        invalidateAllRemoteSessionClients(queryClient, { refetchType: "all" }),
        // Also invalidate MCP server queries so the sidebar readiness bar
        // refreshes (AGE-3279).
        invalidateAllGetMcpServer(queryClient, { refetchType: "all" }),
        invalidateAllMcpServers(queryClient, { refetchType: "all" }),
      ]);
      toast.success("Authorization Server updated");
      onClose();
    },
  });

  const submitting = modifyMutation.isPending;
  const submitError = modifyMutation.error
    ? modifyMutation.error instanceof Error && modifyMutation.error.message
      ? modifyMutation.error.message
      : "An unexpected error occurred. Please try again."
    : null;

  // Seed client-derived fields exactly once per sheet open, the first time
  // the client lookup resolves. The sheet body remounts on close (the
  // `{open && <Body />}` pattern in the parent), so the ref resets naturally
  // on the next open — no need to wire it to the open prop. Guarding via a
  // ref instead of a narrow useEffect dependency keeps the linter happy AND
  // prevents subsequent refetches from clobbering in-progress edits.
  const clientFieldsInitializedRef = useRef(false);
  useEffect(() => {
    if (!primaryClient || clientFieldsInitializedRef.current) return;
    setTokenEndpointAuthMethod(
      narrowTokenEndpointAuthMethod(
        primaryClient.tokenEndpointAuthMethod,
        true,
      ) ?? "",
    );
    setAuthAudienceFormat(
      isKnownEnumValue(
        UpdateRemoteSessionClientFormTokenEndpointAuthAudienceFormat,
        primaryClient.tokenEndpointAuthAudienceFormat,
      )
        ? primaryClient.tokenEndpointAuthAudienceFormat
        : undefined,
    );
    setScopeOverride((primaryClient.scope ?? []).join(", "));
    setAudienceOverride(primaryClient.audience ?? "");
    clientFieldsInitializedRef.current = true;
  }, [primaryClient]);

  const supportsAuthMethod =
    primaryClient?.tokenEndpointAuthMethod === undefined ||
    narrowTokenEndpointAuthMethod(
      primaryClient.tokenEndpointAuthMethod,
      true,
    ) !== undefined;
  const supportsClientEditing =
    supportsAuthMethod &&
    (!isPrivateKeyJwtAuthMethod(tokenEndpointAuthMethod) ||
      primaryClient?.tokenEndpointAuthAudienceFormat === undefined ||
      isKnownEnumValue(
        UpdateRemoteSessionClientFormTokenEndpointAuthAudienceFormat,
        primaryClient.tokenEndpointAuthAudienceFormat,
      ));
  const submittable =
    !checking &&
    !!primaryClient &&
    issuerUrl.trim().length > 0 &&
    (!canEditHeaders || headers.valid) &&
    !endpoints.checking &&
    supportsClientEditing;

  const handleSubmit = () => {
    if (!submittable || submitting || logoUploading || !primaryClient) return;
    modifyMutation.mutate();
  };

  return (
    <>
      <div className="flex-1 space-y-6 overflow-y-auto px-6 py-6">
        <Alert
          variant={sharedServerCount > 0 || incomplete ? "warning" : "info"}
          dismissible={false}
        >
          <Stack gap={2}>
            {sharedServerCount > 0 && (
              <Text className="font-medium">
                This{" "}
                {clientOnly ? "client registration" : "Authorization Server"} is
                shared with at least{" "}
                {sharedServerCount === 1
                  ? "1 other MCP server"
                  : `${sharedServerCount} other MCP servers`}
                .
              </Text>
            )}
            {affectedMcpServers.length > 0 && (
              <Text small mono>
                {affectedMcpServers
                  .map((server) => server.name?.trim() || server.id.slice(0, 8))
                  .join(", ")}
              </Text>
            )}
            {checking ? (
              <Text small>Checking other MCP servers…</Text>
            ) : incomplete ? (
              <Text small>Could not check all accessible MCP servers.</Text>
            ) : null}
            <Text small>
              {clientOnly
                ? "Only servers using this client registration get these changes."
                : "Changing URLs affects sign-in and token refresh on every server using this Authorization Server. Credentials, scopes and audience apply only to servers using this client registration."}{" "}
              Saving doesn’t sign people out. If a connection can’t refresh,
              they may need to sign in again.
            </Text>
            <Text small>
              Other servers may use these settings through their MCP sign-in or
              be outside your access.
            </Text>
            {issuerSaved && submitError && (
              <Text small>
                The Authorization Server changes were saved. Closing won’t undo
                them. Check the error below before retrying.
              </Text>
            )}
            {migrate.isSuccess && (
              <Text small>
                The callback URL migration was saved separately.
              </Text>
            )}
            {onChooseSignIn && (
              <>
                <Text small>
                  Discard unsaved edits and choose a different MCP sign-in for
                  this server.
                </Text>
                <Button
                  variant="secondary"
                  disabled={submitting || logoUploading || migrate.isPending}
                  onClick={onChooseSignIn}
                >
                  <Button.Text>Choose sign-in for this server only</Button.Text>
                </Button>
              </>
            )}
          </Stack>
        </Alert>

        <IssuerUrlField
          issuerUrl={issuerUrl}
          onIssuerUrlSettled={setSettledIssuerUrl}
          duplicateWarning={
            <IssuerDuplicateWarning
              matches={duplicateMatches}
              viewerScope="project"
            />
          }
          onIssuerUrlChange={(value) => {
            if (value.trim() !== issuerUrl.trim()) headers.reset();
            setIssuerUrl(value);
            // Any edit invalidates the last blur, so a warning cannot outlive
            // the URL it describes.
            setSettledIssuerUrl("");
            clearDiscoverError();
            // Same reset semantics as Attach: when the URL diverges from the
            // settled state, every downstream field was tied to that prior
            // URL. Clear them until discovery answers for the new one. Client
            // credentials and auth method stay with the existing client record,
            // which the update retains unless the operator explicitly changes
            // them. Going back to the saved URL brings the saved values back.
            const settledUrl = discoveredSnapshot?.url ?? savedIssuer.issuerUrl;
            if (
              issuerUrl.trim() === settledUrl &&
              value.trim() !== settledUrl
            ) {
              resetEndpointState();
              setClientSecret("");
              setScopeOverride("");
              setAudienceOverride("");
            }
            if (
              issuerUrl.trim() !== savedIssuer.issuerUrl &&
              value.trim() === savedIssuer.issuerUrl
            ) {
              resetEndpointState(savedIssuer);
              setScopeOverride((primaryClient?.scope ?? []).join(", "));
              setAudienceOverride(primaryClient?.audience ?? "");
            }
          }}
        />

        <Stack gap={2}>
          <Label className="text-muted-foreground text-xs">Slug</Label>
          <Text small mono>
            {issuer.slug}
          </Text>
          <Text muted small>
            Slug is the stable identifier for this Authorization Server and
            can't be renamed here.
          </Text>
        </Stack>

        <Stack gap={2}>
          <Label className="text-muted-foreground text-xs">
            Display name (optional)
          </Label>
          <Input
            value={name}
            onChange={setName}
            placeholder="My Authorization Server"
          />
          <Text muted small>
            Friendly label shown in the dashboard. Clear it to fall back to the
            Issuer URL.
          </Text>
        </Stack>

        <AssetImageUploadField
          tier="project"
          value={logoAssetId}
          onChange={setLogoAssetId}
          onUploadingChange={setLogoUploading}
          description="Shown beside this Authorization Server in the dashboard and on the connect consent page. Saved with your other changes."
        />

        {canEditHeaders && headers.fields}

        <EndpointsFields
          authorizationEndpoint={authorizationEndpoint}
          tokenEndpoint={tokenEndpoint}
          registrationEndpoint={registrationEndpoint}
          jwksUri={jwksUri}
          checking={endpoints.checking}
          fromMetadata={endpoints.fromMetadata}
          problem={endpoints.problem}
          onRetry={endpoints.retry}
          onAuthorizationEndpointChange={setAuthorizationEndpoint}
          onTokenEndpointChange={setTokenEndpoint}
          onRegistrationEndpointChange={setRegistrationEndpoint}
          onJwksUriChange={setJwksUri}
        />

        {primaryClient && (
          <LegacyCallbackAlert
            legacyCallbackUrl={primaryClient.legacyCallbackUrl}
            callbackUrl={primaryClient.callbackUrl}
            onMigrate={() => migrate.mutate(primaryClient.id)}
            isMigrating={migrate.isPending}
            canMigrate={hasAnyScope(["project:write"])}
          />
        )}

        {isLoadingClient ? (
          <div className="border-t pt-6">
            <Skeleton label="Loading client credentials">
              <div className="h-5 w-48" />
              <div className="h-10 w-full" />
              <div className="h-16 w-full" />
              <div className="h-4 w-20" />
              <div className="h-5 w-64" />
              <div className="h-4 w-40" />
              <div className="h-9 w-full" />
              <div className="h-4 w-40" />
              <div className="h-9 w-full" />
            </Skeleton>
          </div>
        ) : (
          <ClientCredentialsFields
            clientId={primaryClient?.clientId ?? ""}
            clientSecret={clientSecret}
            tokenEndpointAuthMethod={tokenEndpointAuthMethod}
            allowPrivateKeyJwt={primaryClient?.jsonWebKeySetId != null}
            unsupportedAuthMethod={!supportsAuthMethod}
            clientIdEditable={false}
            callbackURL={
              primaryClient ? (primaryClient.callbackUrl ?? null) : undefined
            }
            clientSecretLabel="Client Secret (leave blank to keep existing)"
            clientSecretPlaceholder="Type a new secret to rotate"
            onClientIdChange={() => undefined}
            onClientSecretChange={setClientSecret}
            onTokenEndpointAuthMethodChange={
              handleTokenEndpointAuthMethodChange
            }
          />
        )}

        {isPrivateKeyJwtAuthMethod(tokenEndpointAuthMethod) && (
          <ClientAssertionAudienceField
            value={
              authAudienceFormat ??
              primaryClient?.tokenEndpointAuthAudienceFormat ??
              UpdateRemoteSessionClientFormTokenEndpointAuthAudienceFormat.Issuer
            }
            onChange={setAuthAudienceFormat}
            disabled={!supportsClientEditing}
          />
        )}

        <OverridesFields
          scopeOverride={scopeOverride}
          audienceOverride={audienceOverride}
          onScopeOverrideChange={setScopeOverride}
          onAudienceOverrideChange={setAudienceOverride}
          scopeOptions={issuer.scopesSupported}
        />

        {!supportsClientEditing && (
          <Text small muted>
            Refresh the page before editing this unsupported client
            configuration.
          </Text>
        )}

        {submitError && (
          <Alert variant="error" dismissible={false}>
            {submitError}
          </Alert>
        )}
      </div>

      <SheetFooter className="flex-row items-center justify-end gap-2 border-t px-6 py-4">
        <Button variant="secondary" disabled={submitting} onClick={onClose}>
          <Button.Text>Cancel</Button.Text>
        </Button>
        <Button
          variant="primary"
          disabled={
            !submittable || submitting || logoUploading || isLoadingClient
          }
          onClick={handleSubmit}
        >
          <Button.Text>
            {submitting
              ? "Saving…"
              : clientOnly
                ? "Save client settings"
                : sharedServerCount > 0 || incomplete || issuerChanged
                  ? "Save for all affected servers"
                  : "Save"}
          </Button.Text>
        </Button>
      </SheetFooter>
    </>
  );
}
