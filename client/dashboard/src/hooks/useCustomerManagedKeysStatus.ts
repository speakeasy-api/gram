import { useOrganization } from "@/contexts/Auth";
import { useProductFeatures } from "@gram/client/react-query/productFeatures.js";

// CustomerManagedKeysStatus is what is known about the organization's
// customer-managed keys entitlement.
export type CustomerManagedKeysStatus =
  | "enabled"
  | "disabled"
  | "loading"
  // The lookup failed. The pages still render, as the gate does, and their
  // requests go ahead: the API enforces the entitlement regardless.
  | "unknown";

// useCustomerManagedKeysStatus reports the organization's customer-managed
// keys entitlement, so a caller can hold back requests the API would refuse
// while still loading pages when the lookup itself fails.
export function useCustomerManagedKeysStatus(): CustomerManagedKeysStatus {
  const organization = useOrganization();
  const { data: features, isError } = useProductFeatures(
    { organizationId: organization.id },
    undefined,
    { staleTime: 30_000, throwOnError: false },
  );

  if (features?.customerManagedEncryptionKeysEnabled === true) return "enabled";
  if (features?.customerManagedEncryptionKeysEnabled === false) {
    return "disabled";
  }
  return isError ? "unknown" : "loading";
}

// useCustomerManagedKeysRequestsAllowed reports whether a data encryption key
// request should be sent now: once the entitlement is known to be enabled, or
// when the lookup failed and the API is left to decide.
export function useCustomerManagedKeysRequestsAllowed(): boolean {
  const status = useCustomerManagedKeysStatus();
  return status === "enabled" || status === "unknown";
}
