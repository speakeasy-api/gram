import { InlineEmptyState } from "@/components/inline-empty-state";
import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import { DotRow } from "@/components/ui/DotRow";
import { DotTable } from "@/components/ui/DotTable";
import { Icon } from "@/components/ui/Icon";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { Text } from "@/components/ui/Text";
import { HumanizeDateTime } from "@/lib/dates";
import { useOrgRoutes } from "@/routes";
import type { OrgEncryptionKey } from "@gram/client/models/components/orgencryptionkey.js";
import { useGramContext } from "@gram/client/react-query/_context.js";
import { buildOrgEncryptionKeysQuery } from "@gram/client/react-query/orgEncryptionKeys";
import { useQuery } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { useState } from "react";
import { useCustomerManagedKeysRequestsAllowed } from "@/hooks/useCustomerManagedKeysStatus";
import { ListSection } from "../ListSection";
import { providerLabel, providerSlug } from "../providers";
import { CreateDataEncryptionKeySheet } from "./CreateDataEncryptionKeySheet";

const SECTION_DESCRIPTION =
  "Keys registered to protect your organization's stored data, such as credentials and integration keys. Registering or verifying a key does not change which key protects your data.";

// DataEncryptionKeysSection lists the keys that can protect the organization's
// stored data: the Speakeasy-managed key, once a feature has encrypted for the
// organization, and every customer-managed key an admin registered. Listing a
// key says nothing about whether it is the one in use.
export function DataEncryptionKeysSection({
  organizationId,
  isCurrentOrganization,
}: {
  organizationId: string;
  isCurrentOrganization: () => boolean;
}): JSX.Element {
  const client = useGramContext();
  const [createOpen, setCreateOpen] = useState(false);
  const requestsAllowed = useCustomerManagedKeysRequestsAllowed();
  const keysQuery = buildOrgEncryptionKeysQuery(client);
  const { data, isPending, isError, refetch } = useQuery({
    ...keysQuery,
    queryKey: [...keysQuery.queryKey, { organizationId }],
    // The API refuses an organization without the entitlement; wait until it
    // is known rather than send a request bound to fail.
    enabled: requestsAllowed,
    // A failure renders inline, so the signing sections beside it stay usable.
    throwOnError: false,
  });
  const keys = data?.keys ?? [];

  const createButton = (variant: "primary" | "secondary") => (
    <RequireScope
      scope="org:admin"
      resourceId={organizationId}
      level="component"
    >
      <Button size="sm" variant={variant} onClick={() => setCreateOpen(true)}>
        <Button.LeftIcon>
          <Plus />
        </Button.LeftIcon>
        <Button.Text>New data encryption key</Button.Text>
      </Button>
    </RequireScope>
  );

  return (
    <>
      <ListSection
        eyebrow="Data encryption keys"
        description={SECTION_DESCRIPTION}
        // Registration stays available when the list fails to load: the
        // create endpoint may still work.
        action={
          keys.length > 0 || isError ? createButton("secondary") : undefined
        }
      >
        <KeyTable
          keys={keys}
          isPending={isPending}
          isError={isError}
          onRetry={() => void refetch()}
          createButton={createButton("primary")}
        />
      </ListSection>

      <CreateDataEncryptionKeySheet
        open={createOpen}
        onOpenChange={setCreateOpen}
        isCurrentOrganization={isCurrentOrganization}
      />
    </>
  );
}

function KeyTable({
  keys,
  isPending,
  isError,
  onRetry,
  createButton,
}: {
  keys: OrgEncryptionKey[];
  isPending: boolean;
  isError: boolean;
  onRetry: () => void;
  createButton: React.ReactNode;
}): JSX.Element {
  const orgRoutes = useOrgRoutes();

  if (isError) {
    return (
      <InlineEmptyState
        icon="triangle-alert"
        heading="Couldn't load data encryption keys"
        action={
          <Button size="sm" variant="secondary" onClick={onRetry}>
            <Button.Text>Retry</Button.Text>
          </Button>
        }
      />
    );
  }

  if (isPending) {
    return <SkeletonTable label="Loading data encryption keys" />;
  }

  if (keys.length === 0) {
    return (
      <InlineEmptyState
        icon="key-square"
        heading="Protect your data with your own key"
        description="Register a symmetric key from your Cloud KMS. Registering a key does not start using it."
        action={createButton}
      />
    );
  }

  const headers = [
    { label: "Name" },
    { label: "Provider" },
    { label: "Managed by" },
    { label: "Created" },
  ];

  return (
    <DotTable headers={headers}>
      {keys.map((key) => (
        <DotRow
          key={key.id}
          icon={
            <Icon name="key-square" className="text-muted-foreground h-5 w-5" />
          }
          href={orgRoutes.dataEncryption.keyDetail.href(
            providerSlug(key.provider),
            key.id,
          )}
          ariaLabel={`View data encryption key ${key.name}`}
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
              {providerLabel(key.provider)}
            </Text>
          </td>
          <td className="px-3 py-3">
            <Text small muted>
              {key.managed ? "Speakeasy" : "Your organization"}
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
  );
}
