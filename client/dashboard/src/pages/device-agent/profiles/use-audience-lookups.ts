import { useDirectoryRoleMappings } from "@gram/client/react-query/directoryRoleMappings.js";
import { useMembers } from "@gram/client/react-query/members.js";
import { useRoles } from "@gram/client/react-query/roles.js";
import { useMemo } from "react";
import type { AudienceLookups, LookupStatus } from "./profile-model";

function statusOf(query: {
  isPending: boolean;
  isError: boolean;
}): LookupStatus {
  if (query.isError) return "error";
  return query.isPending ? "pending" : "ready";
}

// useAudienceLookups loads the roles, members and directory groups that rule
// audiences name. Each is optional: a failed lookup leaves its audiences
// labeled by kind rather than blocking the page, and its status keeps them
// from being shown as removed.
export function useAudienceLookups(): AudienceLookups & { isPending: boolean } {
  const roles = useRoles(undefined, undefined, { throwOnError: false });
  const members = useMembers(undefined, undefined, { throwOnError: false });
  const directory = useDirectoryRoleMappings(undefined, undefined, {
    throwOnError: false,
  });
  const rolesStatus = statusOf(roles);
  const membersStatus = statusOf(members);
  const groupsStatus = statusOf(directory);
  return useMemo(
    () => ({
      roles: roles.data?.roles ?? [],
      members: members.data?.members ?? [],
      groups: directory.data?.groups ?? [],
      isPending: roles.isPending || members.isPending || directory.isPending,
      status: {
        roles: rolesStatus,
        members: membersStatus,
        groups: groupsStatus,
      },
    }),
    [
      roles.data,
      members.data,
      directory.data,
      roles.isPending,
      members.isPending,
      directory.isPending,
      rolesStatus,
      membersStatus,
      groupsStatus,
    ],
  );
}
