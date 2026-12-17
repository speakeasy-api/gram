import { InlineEmptyState } from "@/components/inline-empty-state";
import { Button } from "@/components/ui/Button";
import { DotRow } from "@/components/ui/DotRow";
import { DotTable } from "@/components/ui/DotTable";
import { Icon } from "@/components/ui/Icon";
import { Stack } from "@/components/ui/Stack";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { Text } from "@/components/ui/Text";
import { HumanizeDateTime } from "@/lib/dates";
import { useOrgRoutes } from "@/routes";
import {
  useCustomerManagedKeysRequestsAllowed,
  useCustomerManagedKeysStatus,
} from "@/hooks/useCustomerManagedKeysStatus";
import { useListExternalKeys } from "@gram/client/react-query/listExternalKeys";
import { useOrgEncryptionKeys } from "@gram/client/react-query/orgEncryptionKeys";
import { providerSlug } from "../../encryption-keys/providers";

// KmsKeysTab lists the keys this credential reaches: signing keys and data
// encryption keys. Deleting a credential is refused while any of them is live,
// so this is also where a reader finds out what is holding a delete up.
//
// No dedicated endpoint: both list results carry external_credential_id, so
// filtering client-side avoids queries that would return the same rows.
export function KmsKeysTab({
  credentialId,
}: {
  credentialId: string;
}): JSX.Element {
  const orgRoutes = useOrgRoutes();
  const entitlement = useCustomerManagedKeysStatus();
  const requestsAllowed = useCustomerManagedKeysRequestsAllowed();
  const signing = useListExternalKeys({ provider: "gcp_kms" }, undefined, {
    throwOnError: false,
  });
  const dataKeys = useOrgEncryptionKeys(undefined, undefined, {
    enabled: requestsAllowed,
    throwOnError: false,
  });

  const keys: CredentialKey[] = [
    ...(signing.data?.keys ?? [])
      .filter((key) => key.externalCredentialId === credentialId)
      .map((key) => ({
        id: key.id,
        name: key.name,
        usedFor: "Signing",
        createdAt: key.createdAt,
        href: orgRoutes.encryptionKeys.keyDetail.href(
          providerSlug(key.provider),
          key.id,
        ),
      })),
    ...(dataKeys.data?.keys ?? [])
      .filter((key) => key.externalCredentialId === credentialId)
      .map((key) => ({
        id: key.id,
        name: key.name,
        usedFor: "Data encryption",
        createdAt: key.createdAt,
        href: orgRoutes.dataEncryption.keyDetail.href(
          providerSlug(key.provider),
          key.id,
        ),
      })),
  ];

  // The data key list is left out only once the entitlement is known to be
  // off. While that lookup is pending, a data encryption key may still turn up.
  const includesDataKeys = entitlement !== "disabled";
  const isPending =
    signing.isPending || (includesDataKeys && dataKeys.isPending);

  // Both lists must settle before claiming no key depends on the credential,
  // but keys already loaded stay in view while the other list loads or retries.
  if (keys.length === 0 && isPending) {
    return <SkeletonTable label="Loading KMS keys" />;
  }

  const dataKeysFailed = includesDataKeys && dataKeys.isError;
  const notices = (
    <>
      {signing.isError && (
        <ListFailure
          heading="Couldn't load signing keys"
          retryLabel="Retry loading signing keys"
          onRetry={() => void signing.refetch()}
        />
      )}
      {dataKeysFailed && (
        <ListFailure
          heading="Couldn't load data encryption keys"
          retryLabel="Retry loading data encryption keys"
          onRetry={() => void dataKeys.refetch()}
        />
      )}
      {isPending && (
        <div role="status">
          <Text small muted>
            Loading more keys…
          </Text>
        </div>
      )}
    </>
  );

  if (keys.length === 0 && (signing.isError || dataKeysFailed)) {
    return <div className="flex flex-col gap-4">{notices}</div>;
  }

  if (keys.length === 0) {
    return (
      <Stack gap={2}>
        <Text muted>No encryption keys use this credential.</Text>
        <Text small muted>
          Keys backed by this credential appear here. While any of them exists,
          this credential cannot be deleted.
        </Text>
      </Stack>
    );
  }

  const headers = [
    { label: "Name" },
    { label: "Used for" },
    { label: "Created" },
  ];

  return (
    <div className="flex flex-col gap-4">
      {notices}
      <Text small muted>
        Deleting this credential is refused while any of these keys exists,
        because they would have no way to reach your KMS afterwards.
      </Text>
      <DotTable headers={headers}>
        {keys.map((key) => (
          <DotRow
            key={key.id}
            icon={
              <Icon
                name="key-square"
                className="text-muted-foreground h-5 w-5"
              />
            }
            href={key.href}
            ariaLabel={`View encryption key ${key.name}`}
          >
            <td className="px-3 py-3">
              <Text
                variant="subheading"
                as="div"
                className="group-hover:text-primary truncate text-sm transition-colors group-hover:underline"
              >
                {key.name}
              </Text>
            </td>
            <td className="px-3 py-3">
              <Text small muted>
                {key.usedFor}
              </Text>
            </td>
            <td className="px-3 py-3">
              <Text small muted as="div">
                <HumanizeDateTime date={key.createdAt} />
              </Text>
            </td>
          </DotRow>
        ))}
      </DotTable>
    </div>
  );
}

// ListFailure reports one key list that could not be loaded.
function ListFailure({
  heading,
  retryLabel,
  onRetry,
}: {
  heading: string;
  retryLabel: string;
  onRetry: () => void;
}): JSX.Element {
  return (
    <div role="alert">
      <InlineEmptyState
        orientation="horizontal"
        icon="triangle-alert"
        heading={heading}
        action={
          <Button
            size="sm"
            variant="secondary"
            aria-label={retryLabel}
            onClick={onRetry}
          >
            <Button.Text>Retry</Button.Text>
          </Button>
        }
      />
    </div>
  );
}

// CredentialKey is one key the credential reaches, of either kind.
type CredentialKey = {
  id: string;
  name: string;
  usedFor: string;
  createdAt: Date;
  href: string;
};
