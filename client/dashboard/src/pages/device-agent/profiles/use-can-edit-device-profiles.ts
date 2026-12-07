import { useOrganization } from "@/contexts/Auth";
import { useRBAC } from "@/hooks/useRBAC";

// useCanEditDeviceProfiles reports whether the viewer may change profiles and
// rules. Anyone with org:read sees them; changes and Check a person need
// org:admin, as the management API requires.
export function useCanEditDeviceProfiles(): boolean {
  const { hasScope } = useRBAC();
  const organization = useOrganization();
  return hasScope("org:admin", organization.id);
}
