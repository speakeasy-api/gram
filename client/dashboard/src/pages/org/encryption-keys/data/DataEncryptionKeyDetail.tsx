import { CustomerManagedKeysGate } from "@/components/customer-managed-keys-gate";
import { useCustomerManagedKeysRequestsAllowed } from "@/hooks/useCustomerManagedKeysStatus";
import { DetailHero } from "@/components/detail-hero";
import {
  InfoField,
  InfoFieldGrid,
  InfoSection,
  InfoText,
} from "@/components/detail-fields";
import { Page } from "@/components/page-layout";
import { DetailBody } from "@/components/detail-body";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { DangerSettingsSection } from "@/components/page-templates";
import { RequireScope } from "@/components/require-scope";
import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { CopyButton } from "@/components/ui/CopyButton";
import { Heading } from "@/components/ui/Heading";
import { Skeleton } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import { useOrganization } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";
import { HumanizeDateTime } from "@/lib/dates";
import { handleError } from "@/lib/errors";
import { useOrgRoutes } from "@/routes";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { OrgEncryptionKey } from "@gram/client/models/components/orgencryptionkey.js";
import type { VerifyOrgEncryptionKeyResult } from "@gram/client/models/components/verifyorgencryptionkeyresult.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useDeleteOrgEncryptionKeyMutation } from "@gram/client/react-query/deleteOrgEncryptionKey";
import {
  queryKeyOrgEncryptionKey,
  useOrgEncryptionKey,
} from "@gram/client/react-query/orgEncryptionKey";
import { invalidateAllOrgEncryptionKeys } from "@gram/client/react-query/orgEncryptionKeys";
import { useVerifyOrgEncryptionKeyMutation } from "@gram/client/react-query/verifyOrgEncryptionKey";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { Link, Navigate, Outlet, useParams } from "react-router";
import { toast } from "sonner";
import { providerFromSlug, providerLabel } from "../providers";
import { BackingCredential } from "../BackingCredential";
import { verifyHeadline } from "./verify";

const ORG_READ_SCOPES: Scope[] = ["org:read", "org:admin"];

// DataEncryptionRoot gates every data encryption key page on the read scope and
// the customer-managed keys entitlement, like the Encryption Keys page itself.
export function DataEncryptionRoot(): JSX.Element {
  const organization = useOrganization();
  // Checked against the organization, as the API checks it, so an exclusion
  // for this organization refuses the page instead of leaving it loading.
  return (
    <RequireScope
      scope={ORG_READ_SCOPES}
      resourceId={organization.id}
      level="page"
    >
      <CustomerManagedKeysGate>
        <Outlet />
      </CustomerManagedKeysGate>
    </RequireScope>
  );
}

// The keys are listed on the Encryption Keys page; the bare /data-encryption
// URL only exists so the detail pages have a parent segment of their own.
export function DataEncryptionIndex(): JSX.Element {
  const orgRoutes = useOrgRoutes();
  return <Navigate to={orgRoutes.encryptionKeys.href()} replace />;
}

export default function DataEncryptionKeyDetail(): JSX.Element {
  const { provider: providerParam = "", keyId = "" } = useParams<{
    provider: string;
    keyId: string;
  }>();
  const orgRoutes = useOrgRoutes();
  const organization = useOrganization();
  const listHref = orgRoutes.encryptionKeys.href();

  // Only GCP keys exist today. A hand-edited provider segment must read as
  // not found rather than load a key under the wrong provider.
  const isGcp = providerFromSlug(providerParam) === "gcp_kms";

  // DataEncryptionRoot already gates the page on the read scope; the fetch
  // checks it too so it never fires before grants have loaded.
  const { hasAnyScope } = useRBAC();
  const canRead = hasAnyScope(ORG_READ_SCOPES, organization.id);

  const requestsAllowed = useCustomerManagedKeysRequestsAllowed();
  const query = useOrgEncryptionKey({ id: keyId }, undefined, {
    // The API refuses an organization without the entitlement; wait until it
    // is known rather than send a request bound to fail.
    enabled: isGcp && keyId !== "" && canRead && requestsAllowed,
    throwOnError: false,
  });
  const key = query.data;
  // A malformed id is refused as a bad request; to the reader it is the same
  // as an id that names no key.
  const missing =
    !isGcp ||
    (query.error instanceof GramError &&
      (query.error.statusCode === 404 || query.error.statusCode === 400));

  // The parent segment only redirects to the Encryption Keys list, so its
  // crumb names and links to that page directly.
  const breadcrumbs = (
    <Page.Header.Breadcrumbs
      substitutions={{
        "data-encryption": "Encryption Keys",
        [keyId]: key?.name,
      }}
      urlSubstitutions={{
        [`/${orgRoutes.dataEncryption.url}`]: `/${orgRoutes.encryptionKeys.url}`,
      }}
      // The provider segment is part of the key's path but has no page of its
      // own, so a crumb for it would link to a route nothing matches.
      skipSegments={[providerParam]}
    />
  );

  if (missing || (query.isError && !key)) {
    return (
      <Page>
        <Page.Header>{breadcrumbs}</Page.Header>
        <Page.Body>
          {missing ? (
            <InlineEmptyState
              icon="key-square"
              heading="Data encryption key not found"
              description="It may have been deleted."
              action={
                <Button variant="secondary" asChild>
                  <Link to={listHref}>Back to encryption keys</Link>
                </Button>
              }
            />
          ) : (
            <InlineEmptyState
              icon="triangle-alert"
              heading="Couldn't load this data encryption key"
              action={
                <Button
                  variant="secondary"
                  onClick={() => void query.refetch()}
                >
                  <Button.Text>Retry</Button.Text>
                </Button>
              }
            />
          )}
        </Page.Body>
      </Page>
    );
  }

  return (
    <Page>
      <Page.Header>{breadcrumbs}</Page.Header>
      <Page.Body fullWidth noPadding className="gap-0">
        {key ? (
          <>
            <KeyHero encryptionKey={key} />
            <DetailBody spacing="loose">
              <KeyOverview key={key.id} encryptionKey={key} />
              {/* Keyed by key so an open confirmation never carries over to
                  another key when the route reuses this page. */}
              {!key.managed && (
                <KeyDangerZone key={key.id} encryptionKey={key} />
              )}
            </DetailBody>
          </>
        ) : (
          <DetailBody>
            <Skeleton label="Loading data encryption key">
              <div className="h-5 w-48" />
              <div className="h-5 w-96" />
              <div className="h-5 w-64" />
            </Skeleton>
          </DetailBody>
        )}
      </Page.Body>
    </Page>
  );
}

function KeyHero({
  encryptionKey,
}: {
  encryptionKey: OrgEncryptionKey;
}): JSX.Element {
  return (
    <DetailHero>
      <Page.Eyebrow />
      <Text small muted>
        {encryptionKey.managed
          ? "Speakeasy-managed data encryption key"
          : `Data encryption key · ${providerLabel(encryptionKey.provider)}`}
      </Text>
      <Heading variant="h1" className="break-all normal-case">
        {encryptionKey.name}
      </Heading>
    </DetailHero>
  );
}

function KeyOverview({
  encryptionKey,
}: {
  encryptionKey: OrgEncryptionKey;
}): JSX.Element {
  const organization = useOrganization();
  const [result, setResult] = useState<VerifyOrgEncryptionKeyResult | null>(
    null,
  );
  const verify = useVerifyOrgEncryptionKeyMutation({
    onSuccess: (data) => setResult(data),
    onError: (error) => {
      console.error("Verify data encryption key failed", error);
    },
  });
  const verifyError = verify.error
    ? verify.error instanceof GramError && verify.error.statusCode === 429
      ? "Too many checks in a short time. Wait a minute and try again."
      : "The check could not run. Try again."
    : null;

  const handleVerify = () => {
    // A live probe: drop the prior result so a failed re-run never shows a
    // stale "Verified" panel beside the new error.
    setResult(null);
    verify.mutate({
      security: { sessionHeaderGramSession: "" },
      request: { id: encryptionKey.id },
    });
  };

  return (
    <div className="flex max-w-4xl flex-col gap-8">
      <InfoSection title="Key">
        <InfoFieldGrid>
          <InfoField label="Name">
            <InfoText>{encryptionKey.name}</InfoText>
          </InfoField>
          <InfoField label="Provider">
            <InfoText>{providerLabel(encryptionKey.provider)}</InfoText>
          </InfoField>
          <InfoField label="Managed by">
            <InfoText>
              {encryptionKey.managed ? "Speakeasy" : "Your organization"}
            </InfoText>
          </InfoField>
        </InfoFieldGrid>
        {/* Full width: a crypto key path is long enough that a narrow column
            would wrap it into several lines of mono text. */}
        <InfoField label="Resource name">
          <span className="flex items-center gap-1">
            <InfoText mono>{encryptionKey.resourceName}</InfoText>
            <CopyButton
              size="xs"
              text={encryptionKey.resourceName}
              tooltip="Copy resource name"
            />
          </span>
        </InfoField>
        {encryptionKey.customerGrantReference && (
          <InfoField label="Granted identity">
            <InfoText mono>{encryptionKey.customerGrantReference}</InfoText>
          </InfoField>
        )}
        <InfoField label="Created">
          <InfoText>
            <HumanizeDateTime date={encryptionKey.createdAt} />
          </InfoText>
        </InfoField>
      </InfoSection>

      {encryptionKey.managed ? (
        <InfoSection title="Access">
          <Text small muted>
            Speakeasy created this key in its own Cloud KMS key ring and
            controls access to it.
          </Text>
        </InfoSection>
      ) : (
        <InfoSection title="Access">
          <Text small muted>
            Speakeasy reaches this key by impersonating the service account
            named by the credential below. That service account needs the
            roles/cloudkms.cryptoKeyEncrypterDecrypter role on the key.
          </Text>
          {encryptionKey.externalCredentialId && (
            <BackingCredential
              credentialId={encryptionKey.externalCredentialId}
              missingMessage="No longer available. Speakeasy cannot use this key until it points at a live credential."
            />
          )}
        </InfoSection>
      )}

      {/* A Speakeasy-managed key is Speakeasy's to keep working; a failed
          check would give the customer nothing to act on. */}
      {!encryptionKey.managed && (
        <InfoSection title="Verify">
          <Text small muted>
            Check that Speakeasy can encrypt and decrypt with this key. Nothing
            is stored, and each check performs real operations against your KMS.
          </Text>
          <RequireScope
            scope="org:admin"
            resourceId={organization.id}
            level="component"
            reason="Verifying a key requires an organization admin."
          >
            <div>
              <Button onClick={handleVerify} disabled={verify.isPending}>
                <Button.Text>
                  {verify.isPending ? "Verifying…" : "Verify key"}
                </Button.Text>
              </Button>
            </div>
          </RequireScope>
          {verifyError && (
            <Alert variant="error" dismissible={false}>
              {verifyError}
            </Alert>
          )}
          {result && (
            <div className="border-border flex flex-col gap-1 border p-4">
              <Text small className="font-medium">
                {result.verified ? "Verified" : "Not verified"}
              </Text>
              <Text small>{verifyHeadline(result.keyProbeOutcome)}</Text>
              {result.detail && (
                <Text small muted>
                  {result.detail}
                </Text>
              )}
            </div>
          )}
        </InfoSection>
      )}
    </div>
  );
}

function KeyDangerZone({
  encryptionKey,
}: {
  encryptionKey: OrgEncryptionKey;
}): JSX.Element {
  const orgRoutes = useOrgRoutes();
  const organization = useOrganization();
  const queryClient = useQueryClient();
  // A delete can finish after the admin has left this key's page, which
  // unmounts this component; only a delete finished here navigates.
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const [open, setOpen] = useState(false);
  const remove = useDeleteOrgEncryptionKeyMutation({
    onSuccess: async (_, variables) => {
      const deletedId = variables.request.id;
      // Leave only if the admin is still on the deleted key's page, and
      // before refetching it, which would flash the not-found state.
      if (mounted.current) {
        setOpen(false);
        orgRoutes.encryptionKeys.goTo();
      }
      // Drop the deleted key's cached detail, so its URL reads from the
      // server again instead of showing the deleted key.
      queryClient.removeQueries({
        queryKey: queryKeyOrgEncryptionKey({ id: deletedId }),
      });
      await invalidateAllOrgEncryptionKeys(queryClient);
      toast.success("Data encryption key deleted");
    },
    onError: (error) => {
      // The conflict is shown in the dialog, where the admin has to read it.
      if (error instanceof GramError && error.statusCode === 409) return;
      handleError(error, { title: "Couldn't delete the data encryption key" });
    },
  });

  // A key that still protects the organization's data is refused with a
  // conflict; that refusal is the one the admin has to read and act on.
  const deleteError =
    remove.error instanceof GramError && remove.error.statusCode === 409
      ? "This key still protects your organization's data, so it cannot be deleted while it is in use."
      : null;

  return (
    <RequireScope
      scope="org:admin"
      resourceId={organization.id}
      level="section"
      fallback={
        <Text small muted>
          Only organization admins can delete this key.
        </Text>
      }
    >
      <DangerSettingsSection>
        <DangerSettingsSection.Header>
          <DangerSettingsSection.Title>Danger zone</DangerSettingsSection.Title>
        </DangerSettingsSection.Header>
        <DangerSettingsSection.Panel>
          <DangerSettingsSection.Body className="flex flex-wrap items-center justify-between gap-4">
            <div className="space-y-1">
              <Text className="text-sm font-semibold">Delete this key</Text>
              <Text small muted className="max-w-xl">
                Speakeasy forgets this key; it stays untouched in your KMS. A
                key that still protects your organization's data cannot be
                deleted.
              </Text>
            </div>
            <Button
              variant="destructive-primary"
              onClick={() => {
                remove.reset();
                setOpen(true);
              }}
            >
              Delete key
            </Button>
          </DangerSettingsSection.Body>
        </DangerSettingsSection.Panel>
      </DangerSettingsSection>

      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title="Delete data encryption key"
        description={
          <>
            Delete <span className="font-semibold">{encryptionKey.name}</span>?
            Speakeasy forgets this key; it stays untouched in your KMS.
          </>
        }
        confirmLabel="Delete key"
        pendingLabel="Deleting…"
        isPending={remove.isPending}
        error={deleteError}
        onConfirm={() =>
          remove.mutate({
            security: { sessionHeaderGramSession: "" },
            request: { id: encryptionKey.id },
          })
        }
      />
    </RequireScope>
  );
}
