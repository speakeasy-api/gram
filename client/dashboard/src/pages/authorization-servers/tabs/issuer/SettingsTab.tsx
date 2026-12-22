import { useIssuerStaticHeaders } from "../../IssuerStaticHeaders";
import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { AssetImageUploadField } from "@/components/asset-image-upload-field";
import { RequireScope } from "@/components/require-scope";
import { useIsPlatformAdmin } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";
import { Label } from "@/components/ui/Label";
import { Switch } from "@/components/ui/Switch";
import { Text } from "@/components/ui/Text";
import { ScopeMultiSelect } from "@/lib/authorization-servers";
import { useRoutes } from "@/routes";
import type { UpdateIssuerRequestBody } from "@gram/client/models/components/updateissuerrequestbody.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import { invalidateAllOrganizationRemoteSessionIssuer } from "@gram/client/react-query/organizationRemoteSessionIssuer.js";
import { invalidateAllOrganizationRemoteSessionIssuers } from "@gram/client/react-query/organizationRemoteSessionIssuers.js";
import { useRefreshOrganizationRemoteSessionIssuerMetadataMutation } from "@gram/client/react-query/refreshOrganizationRemoteSessionIssuerMetadata.js";
import { useUpdateOrganizationRemoteSessionIssuerMutation } from "@gram/client/react-query/updateOrganizationRemoteSessionIssuer.js";
import { Alert } from "@/components/ui/Alert";
import { FooterSaveButton } from "@/components/detail/settings-section";
import { Button } from "@/components/ui/Button";
import { ExistingIssuerLink } from "../../ExistingIssuerLink";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { toast } from "sonner";
import {
  EndpointsFields,
  IssuerUrlField,
} from "../../../mcp/x/tabs/settings/sections/authentication/IssuerFormFields";
import {
  useAutomaticIssuerDiscovery,
  useIssuerDiscovery,
} from "../../../mcp/x/tabs/settings/sections/authentication/useIssuerDiscovery";
import { IssuerDuplicateWarning } from "../../../mcp/x/tabs/settings/sections/authentication/IssuerDuplicateWarning";
import { useIssuerDuplicatePreflight } from "../../../mcp/x/tabs/settings/sections/authentication/useIssuerDuplicatePreflight";
import { DeleteIssuerDialog } from "../../AuthorizationServers";
import { issuerDisplayName } from "../../issuerDisplay";
import { SettingsField, SettingsSection } from "../../issuerSettingsFields";
import { buildUpdateIssuerForm } from "../../issuerSettingsForm";
import { IssuerTunnelSelector } from "./IssuerTunnelSelector";

type Section = "identity" | "configuration" | "scopes" | "clientSetup";

export function SettingsTab({
  issuer,
}: {
  issuer: RemoteSessionIssuer;
}): JSX.Element {
  const routes = useRoutes();
  const queryClient = useQueryClient();
  const [name, setName] = useState(issuer.name ?? "");
  // Seeded from the saved issuer like name: buildUpdateIssuerForm always sends
  // this field and reads "" as "clear to NULL", so starting from anything but
  // the stored value would wipe the logo when the name or slug is saved.
  const [logoAssetId, setLogoAssetId] = useState(issuer.logoAssetId ?? "");
  // Save is held while a logo upload is in flight: submitting mid-upload
  // would persist the pre-upload value and silently drop the picked logo.
  const [logoUploading, setLogoUploading] = useState(false);
  const [slug, setSlug] = useState(issuer.slug);
  const [clientSetupDocumentationUrl, setClientSetupDocumentationUrl] =
    useState(issuer.clientSetupDocumentationUrl ?? "");
  const [tunneledMcpServerId, setTunneledMcpServerId] = useState(
    issuer.tunneledMcpServerId ?? "",
  );
  // Seeded from the saved override: buildUpdateIssuerForm always sends it and
  // reads a blank field as "clear", so any other seed would drop the override
  // on the next unrelated save.
  const [scopeOverride, setScopeOverride] = useState<string[]>(
    issuer.scopeOverride ?? [],
  );
  // Undefined until the operator flips the switch, so it tracks the saved
  // value and a save only sends the flag when it was deliberately changed:
  // an unrelated save must not write false over a NULL the issuer never set.
  const [omitScopeFallback, setOmitScopeFallback] = useState<
    boolean | undefined
  >(undefined);
  const omitScopeFallbackChecked =
    omitScopeFallback ?? issuer.omitScopeFallback ?? false;
  const [showDelete, setShowDelete] = useState(false);
  const isPlatformAdmin = useIsPlatformAdmin();
  const { hasAnyScope } = useRBAC();
  const isSupportSession = useIsSupportSession();
  const hasOrgAdminScope = !isSupportSession && hasAnyScope(["org:admin"]);

  // Issuer URL + endpoints + discovery live in the shared hook, seeded from the
  // saved issuer.
  const discovery = useIssuerDiscovery(
    {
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
      // Preserved as null when never captured — no `?? []`, which would claim
      // the issuer advertises no PKCE methods.
      codeChallengeMethodsSupported:
        issuer.codeChallengeMethodsSupported ?? null,
      clientIdMetadataDocumentSupported:
        issuer.clientIdMetadataDocumentSupported,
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
    },
    // Seed the saved values but not a discovery snapshot, so a save sends
    // discovered metadata only after a new discovery. This tab edits
    // organization-level issuers too, which have no project to authorize
    // against, so metadata is fetched through the org-scoped endpoint.
    { seedSnapshot: false, scope: "organization" },
  );
  const {
    issuerUrl,
    setIssuerUrl,
    authorizationEndpoint,
    setAuthorizationEndpoint,
    tokenEndpoint,
    setTokenEndpoint,
    registrationEndpoint,
    setRegistrationEndpoint,
    jwksUri,
    setJwksUri,
    discoveredSnapshot,
    clearDiscoverError,
    resetEndpointState,
    invalidateHeaderDiscovery,
  } = discovery;

  const headers = useIssuerStaticHeaders({
    savedNames: issuer.staticHeaderNames,
    savedUrl: issuer.issuer,
    issuerUrl,
    onEdit: invalidateHeaderDiscovery,
  });
  // The section the current or last save came from, so its error shows there.
  const [savingSection, setSavingSection] = useState<Section>();
  // A discovery can change metadata that has no field, so an unsaved one counts
  // as an edit even when every endpoint still matches.
  const [savedSnapshot, setSavedSnapshot] =
    useState<typeof discoveredSnapshot>(null);
  const invalidateIssuer = () =>
    Promise.all([
      invalidateAllOrganizationRemoteSessionIssuer(queryClient, {
        refetchType: "all",
      }),
      invalidateAllOrganizationRemoteSessionIssuers(queryClient, {
        refetchType: "all",
      }),
    ]);
  // Runs after each save of the connection settings, with the saved headers.
  const rereadMetadata =
    useRefreshOrganizationRemoteSessionIssuerMetadataMutation({
      onSuccess: ({ issuer: updated }) => {
        // The fields are seeded on mount only, so refetching alone would leave
        // them showing the old endpoints.
        setAuthorizationEndpoint(updated.authorizationEndpoint ?? "");
        setTokenEndpoint(updated.tokenEndpoint ?? "");
        setRegistrationEndpoint(updated.registrationEndpoint ?? "");
        setJwksUri(updated.jwksUri ?? "");
      },
      onError: (error) => {
        // An issuer without metadata fails every time, and the Endpoints
        // section already says so. Only losing it is news.
        if (!issuer.endpointsFromMetadata) return;
        toast.warning("Saved, but the endpoints couldn't be re-read", {
          description: error instanceof Error ? error.message : undefined,
        });
      },
      onSettled: invalidateIssuer,
    });
  const update = useUpdateOrganizationRemoteSessionIssuerMutation({
    gcTime: 0,
    onSuccess: async () => {
      // Only the saved section's drafts are settled; the others stay as typed.
      if (savingSection === "configuration") {
        headers.reset();
        setSavedSnapshot(discoveredSnapshot);
      }
      await invalidateIssuer();
      if (savingSection === "configuration") {
        rereadMetadata.mutate({
          request: { riskIDRequestBody: { id: issuer.id } },
        });
      }
      if (savingSection === "scopes") setOmitScopeFallback(undefined);
      toast.success("Authorization Server updated");
    },
  });

  const issuerUrlMatchesSaved = issuerUrl.trim() === issuer.issuer;
  // Discovery goes through the org-scoped endpoint, which requires org:admin,
  // but this page admits org:read.
  const endpoints = useAutomaticIssuerDiscovery(discovery, {
    enabled: hasOrgAdminScope,
    headers: headers.value,
    headersValid: headers.valid,
    saved: {
      issuerUrl: issuer.issuer,
      endpointsFromMetadata: issuer.endpointsFromMetadata,
      metadataLastError: issuer.metadataLastError,
    },
  });

  // Repointing a provider can duplicate an existing one just as creating it
  // can, so the same preflight runs here. It is gated on the URL having
  // diverged from what is saved: while they match, the only record it could
  // report is this one. excludeId covers the remaining case, a
  // normalization-equivalent edit (a trailing slash on your own URL) that the
  // shared candidate set still matches.
  const [settledIssuerUrl, setSettledIssuerUrl] = useState(issuer.issuer);
  const { matches: duplicateMatches } = useIssuerDuplicatePreflight({
    issuerUrl: settledIssuerUrl,
    scope: "organization",
    // Gated on settledIssuerUrl, NOT on issuerUrlMatchesSaved: that flag tracks
    // the live input, and gating on it while keying the query on the settled
    // value lets the two disagree — type a new URL, blur, then type the saved
    // one back without blurring, and the gate closes while the key still points
    // at the other URL.
    enabled: settledIssuerUrl.trim() !== issuer.issuer,
    excludeId: issuer.id,
  });

  const saveError = update.error
    ? update.error instanceof Error && update.error.message
      ? update.error.message
      : "An unexpected error occurred. Please try again."
    : null;

  const tunnelConflict =
    !!tunneledMcpServerId &&
    (headers.value
      ? Object.keys(headers.value).length > 0
      : !!issuer.staticHeaderNames?.length);
  const headersValid = headers.valid && !tunnelConflict;
  const omitScopeFallbackChanged =
    omitScopeFallback !== undefined &&
    omitScopeFallback !== (issuer.omitScopeFallback ?? false);
  const canSetTunnel = isPlatformAdmin && !!issuer.projectId;

  const {
    id,
    name: nameField,
    logoAssetId: logoField,
    slug: slugField,
    clientSetupDocumentationUrl: clientSetupField,
    scopeOverride: scopeOverrideField,
    omitScopeFallback: omitScopeFallbackField,
    ...configurationFields
  } = buildUpdateIssuerForm({
    id: issuer.id,
    name,
    logoAssetId,
    slug,
    clientSetupDocumentationUrl,
    issuerUrl,
    authorizationEndpoint,
    tokenEndpoint,
    registrationEndpoint,
    jwksUri,
    discoveredSnapshot,
    savedIssuerUrl: issuer.issuer,
    scopeOverride,
    omitScopeFallback: omitScopeFallbackChanged ? omitScopeFallback : undefined,
    tunneledMcpServerId: canSetTunnel ? tunneledMcpServerId : undefined,
  });

  // The server leaves omitted fields alone, so each section sends only its own
  // and unsaved edits elsewhere on the page are not saved along with it.
  const sections = {
    identity: {
      label: "Save Authorization Server",
      form: { id, name: nameField, logoAssetId: logoField, slug: slugField },
      changed:
        nameField !== (issuer.name ?? "") ||
        logoField !== (issuer.logoAssetId ?? "") ||
        slugField !== issuer.slug,
      // Saving mid-upload would drop the picked logo.
      valid: !logoUploading,
    },
    configuration: {
      label: "Save issuer configuration",
      form: { id, ...configurationFields, staticHeaders: headers.value },
      changed:
        !issuerUrlMatchesSaved ||
        headers.changed ||
        discoveredSnapshot !== savedSnapshot ||
        configurationFields.authorizationEndpoint !==
          (issuer.authorizationEndpoint ?? "") ||
        configurationFields.tokenEndpoint !== (issuer.tokenEndpoint ?? "") ||
        configurationFields.registrationEndpoint !==
          (issuer.registrationEndpoint ?? "") ||
        configurationFields.jwksUri !== (issuer.jwksUri ?? "") ||
        (canSetTunnel &&
          tunneledMcpServerId !== (issuer.tunneledMcpServerId ?? "")),
      valid: headersValid && !endpoints.checking,
    },
    scopes: {
      label: "Save scopes",
      form: {
        id,
        scopeOverride: scopeOverrideField,
        omitScopeFallback: omitScopeFallbackField,
      },
      changed:
        omitScopeFallbackChanged ||
        JSON.stringify(scopeOverrideField) !==
          JSON.stringify(issuer.scopeOverride ?? []),
      valid: true,
    },
    clientSetup: {
      label: "Save client setup",
      form: { id, clientSetupDocumentationUrl: clientSetupField },
      changed: clientSetupField !== (issuer.clientSetupDocumentationUrl ?? ""),
      valid: true,
    },
  } satisfies Record<
    Section,
    {
      label: string;
      form: UpdateIssuerRequestBody;
      changed: boolean;
      valid: boolean;
    }
  >;

  const saveFooter = (section: Section) => {
    const { label, form, changed, valid } = sections[section];
    return (
      <>
        {saveError && savingSection === section && (
          <Alert variant="error" dismissible={false}>
            {saveError}
          </Alert>
        )}
        <div className="flex justify-end">
          <RequireScope scope="org:admin" level="component" disallowSupport>
            <FooterSaveButton
              aria-label={label}
              pending={update.isPending && savingSection === section}
              disabled={
                !changed ||
                !valid ||
                update.isPending ||
                rereadMetadata.isPending
              }
              onClick={() => {
                if (isSupportSession) return;
                setSavingSection(section);
                update.mutate({ request: { updateIssuerRequestBody: form } });
              }}
            />
          </RequireScope>
        </div>
      </>
    );
  };

  return (
    <div className="flex max-w-2xl flex-col gap-6">
      <SettingsSection
        title="Authorization Server"
        description="How this Authorization Server is labelled in the dashboard."
      >
        <SettingsField label="Display name" value={name} onChange={setName} />
        <SettingsField label="Slug" value={slug} onChange={setSlug} />
        <AssetImageUploadField
          tier="organization"
          value={logoAssetId}
          onChange={setLogoAssetId}
          onUploadingChange={setLogoUploading}
          canEdit={hasOrgAdminScope}
          description="Shown beside this Authorization Server in the dashboard and on the connect consent page. Applied when you save."
        />
        {saveFooter("identity")}
      </SettingsSection>

      <SettingsSection
        title="Issuer configuration"
        description="Where Speakeasy sends people to sign in."
      >
        <IssuerUrlField
          issuerUrl={issuerUrl}
          onIssuerUrlSettled={setSettledIssuerUrl}
          duplicateWarning={
            <IssuerDuplicateWarning
              viewerScope="organization"
              matches={duplicateMatches}
              renderLink={(match) => <ExistingIssuerLink match={match} />}
            />
          }
          onIssuerUrlChange={(value) => {
            if (value.trim() !== issuerUrl.trim()) headers.reset();
            setIssuerUrl(value);
            // Any edit invalidates the last blur, so a warning cannot outlive
            // the URL it describes.
            setSettledIssuerUrl("");
            clearDiscoverError();
            if (value.trim() === issuerUrl.trim()) return;
            // The endpoints belong to the previous URL. Clear them until
            // discovery answers for the new one, or put the saved ones back.
            resetEndpointState(
              value.trim() === issuer.issuer
                ? {
                    authorizationEndpoint: issuer.authorizationEndpoint ?? "",
                    tokenEndpoint: issuer.tokenEndpoint ?? "",
                    registrationEndpoint: issuer.registrationEndpoint ?? "",
                    jwksUri: issuer.jwksUri ?? "",
                    discoveredSnapshot: savedSnapshot,
                  }
                : undefined,
            );
          }}
        />
        <EndpointsFields
          authorizationEndpoint={authorizationEndpoint}
          tokenEndpoint={tokenEndpoint}
          registrationEndpoint={registrationEndpoint}
          jwksUri={jwksUri}
          checking={endpoints.checking || rereadMetadata.isPending}
          fromMetadata={endpoints.fromMetadata}
          problem={endpoints.problem}
          onRetry={endpoints.retry}
          onAuthorizationEndpointChange={setAuthorizationEndpoint}
          onTokenEndpointChange={setTokenEndpoint}
          onRegistrationEndpointChange={setRegistrationEndpoint}
          onJwksUriChange={setJwksUri}
        />
        <IssuerTunnelSelector
          projectId={issuer.projectId}
          value={tunneledMcpServerId}
          onChange={setTunneledMcpServerId}
        />
        {hasOrgAdminScope &&
          (!tunneledMcpServerId ||
            !!issuer.staticHeaderNames?.length ||
            headers.changed) && (
            <div className="space-y-2">
              {headers.fields}
              {tunnelConflict && (
                <Text small>
                  Remove the headers before connecting a tunnel.
                </Text>
              )}
            </div>
          )}
        {saveFooter("configuration")}
      </SettingsSection>

      <SettingsSection
        title="Scopes"
        description="Requested exactly as chosen when neither the client nor the MCP server names scopes, in place of this Authorization Server's supported scopes."
      >
        <div className="flex flex-col gap-1.5">
          <Label id="scope-override-label" htmlFor="scope-override">
            Scope override
          </Label>
          <ScopeMultiSelect
            id="scope-override"
            labelId="scope-override-label"
            options={issuer.scopesSupported ?? []}
            value={scopeOverride}
            onValueChange={setScopeOverride}
            placeholder="No override"
            disabled={!hasOrgAdminScope}
          />
          <Text small muted>
            Choose from the scopes this Authorization Server advertises, or type
            one to add it.
          </Text>
        </div>
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center gap-3">
            <Switch
              aria-labelledby="omit-scope-fallback-label"
              checked={omitScopeFallbackChecked}
              onCheckedChange={setOmitScopeFallback}
            />
            <Label id="omit-scope-fallback-label">
              Request default scopes when the MCP server advertises none
            </Label>
          </div>
          <Text small muted>
            When the MCP server names no scopes (none advertised, pinned, or
            demanded in its challenge) and no client scope or override is set,
            every scope the Authorization Server lists is requested. Turn this
            on to send no scope parameter instead so the Authorization Server
            applies its defaults. Some Authorization Servers reject a request
            without a scope.
          </Text>
        </div>
        {saveFooter("scopes")}
      </SettingsSection>

      <SettingsSection
        title="Client setup"
        description="Documentation linked from the New Client sheet so operators can set up an OAuth client with this Authorization Server themselves."
      >
        <SettingsField
          label="Client setup documentation URL"
          value={clientSetupDocumentationUrl}
          onChange={setClientSetupDocumentationUrl}
        />
        {saveFooter("clientSetup")}
      </SettingsSection>

      <div className="border-destructive/30 flex flex-col gap-2 border p-4">
        <Text className="font-medium">Danger zone</Text>
        <Text small muted>
          Deleting this Authorization Server is permanent. All clients must be
          deleted first.
        </Text>
        <div>
          <RequireScope scope="org:admin" level="component" disallowSupport>
            <Button
              variant="destructive-primary"
              onClick={() => setShowDelete(true)}
            >
              <Button.Text>Delete Authorization Server</Button.Text>
            </Button>
          </RequireScope>
        </div>
      </div>

      {showDelete && (
        <DeleteIssuerDialog
          issuerId={issuer.id}
          issuerLabel={issuerDisplayName(issuer)}
          onClose={() => setShowDelete(false)}
          onDeleted={() => routes.remoteIdentityProviders.goTo()}
        />
      )}
    </div>
  );
}
