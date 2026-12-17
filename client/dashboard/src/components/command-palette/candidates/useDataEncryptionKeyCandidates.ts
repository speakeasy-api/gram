import { useOrganization } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import {
  providerLabel,
  providerSlug,
} from "@/pages/org/encryption-keys/providers";
import { useOrgRoutes } from "@/routes";
import { buildOrgEncryptionKeysQuery } from "@gram/client/react-query/orgEncryptionKeys.js";
import { useProductFeatures } from "@gram/client/react-query/productFeatures.js";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useNavigate } from "react-router";
import type { LauncherCandidate } from "./types";

const DATA_ENCRYPTION_KEYS_STALE_TIME_MS = 30_000;

/**
 * Every data encryption key by name, opening its detail page. The list is one
 * unpaginated call: an organization registers a handful of keys. It is only
 * fetched for an organization with the customer-managed keys entitlement,
 * which the API and the Encryption Keys page both require.
 */
export function useDataEncryptionKeyCandidates({
  enabled,
}: {
  enabled: boolean;
}): LauncherCandidate[] {
  const organization = useOrganization();
  const sdk = useSdkClient();
  const orgRoutes = useOrgRoutes();
  const navigate = useNavigate();

  const { data: features } = useProductFeatures(
    { organizationId: organization.id },
    undefined,
    {
      enabled,
      staleTime: DATA_ENCRYPTION_KEYS_STALE_TIME_MS,
      retry: false,
      throwOnError: false,
    },
  );
  const entitled = features?.customerManagedEncryptionKeysEnabled === true;

  const keysQuery = buildOrgEncryptionKeysQuery(sdk);
  const { data } = useQuery({
    ...keysQuery,
    queryKey: [...keysQuery.queryKey, { organizationId: organization.id }],
    enabled: enabled && entitled,
    staleTime: DATA_ENCRYPTION_KEYS_STALE_TIME_MS,
    retry: false,
    throwOnError: false,
  });

  return useMemo(() => {
    if (!enabled || !entitled) return [];
    return (data?.keys ?? []).map((key): LauncherCandidate => ({
      id: `data-encryption-key:${key.id}`,
      kind: "page",
      title: key.name,
      detail: key.managed
        ? "Data encryption key · Speakeasy-managed"
        : `Data encryption key · ${providerLabel(key.provider)}`,
      keywords: [
        "data encryption key",
        "encryption key",
        "customer-managed key",
        "cmek",
        "kms",
      ],
      verbs: ["open"],
      icon: "key-square",
      group: "Encryption keys",
      run: () => {
        void navigate(
          orgRoutes.dataEncryption.keyDetail.href(
            providerSlug(key.provider),
            key.id,
          ),
        );
      },
    }));
  }, [data, enabled, entitled, navigate, orgRoutes]);
}
