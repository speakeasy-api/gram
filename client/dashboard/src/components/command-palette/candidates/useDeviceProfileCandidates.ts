import { useOrganization } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { useOrgRoutes } from "@/routes";
import { buildDeviceProfilesQuery } from "@gram/client/react-query/deviceProfiles.js";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useNavigate } from "react-router";
import type { LauncherCandidate } from "./types";

const DEVICE_PROFILES_STALE_TIME_MS = 30_000;

/**
 * Every device config profile by name, opening its editor under Profiles. The list is one unpaginated call: an organization has a
 * handful of profiles.
 */
export function useDeviceProfileCandidates({
  enabled,
}: {
  enabled: boolean;
}): LauncherCandidate[] {
  const organization = useOrganization();
  const sdk = useSdkClient();
  const orgRoutes = useOrgRoutes();
  const navigate = useNavigate();

  const profilesQuery = buildDeviceProfilesQuery(sdk);
  const { data } = useQuery({
    ...profilesQuery,
    queryKey: [...profilesQuery.queryKey, organization.id],
    enabled,
    staleTime: DEVICE_PROFILES_STALE_TIME_MS,
    retry: false,
    throwOnError: false,
  });

  return useMemo(() => {
    if (!enabled) return [];
    return (data?.profiles ?? []).map((profile): LauncherCandidate => ({
      id: `device-profile:${profile.id}`,
      kind: "page",
      title: profile.name,
      detail: "Device profile",
      keywords: ["device profile", "profile", "device agent"],
      verbs: ["open"],
      icon: "laptop",
      group: "Device profiles",
      run: () => {
        void navigate(orgRoutes.deviceProfiles.detail.href(profile.id));
      },
    }));
  }, [data, enabled, navigate, orgRoutes]);
}
