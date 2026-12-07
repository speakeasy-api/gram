import type { AccessMember } from "@gram/client/models/components/accessmember.js";
import type {
  PluginAudience,
  PluginAudienceKind,
} from "@gram/client/models/components/pluginaudience.js";
import { useAudiences } from "@gram/client/react-query/audiences";
import { useMembers } from "@gram/client/react-query/members";
import { useMemo } from "react";
import type { MultiSelectGroup } from "@/components/ui/MultiSelect";
import {
  audienceKindForPrincipal,
  audienceMapByUrn,
  describePrincipal,
  isIndividualMemberPrincipal,
  isIndividualUserAssignmentPrincipal,
  memberCountDescription,
  memberMapByUrn,
  principalIcon,
} from "./principals";

const EMAIL_PREFIX = "email:";

const audienceGroups: {
  value: PluginAudienceKind;
  heading: string;
  icon: ReturnType<typeof principalIcon>;
}[] = [
  { value: "everyone", heading: "Everyone", icon: principalIcon("everyone") },
  { value: "role", heading: "Roles", icon: principalIcon("role") },
  {
    value: "directory_group",
    heading: "Directory groups",
    icon: principalIcon("directory_group"),
  },
  {
    value: "directory_attribute",
    heading: "Directory attributes",
    icon: principalIcon("directory_attribute"),
  },
];

function existingAssignmentOption(
  urn: string,
  audienceByUrn: Map<string, PluginAudience>,
  memberByUrn: Map<string, AccessMember>,
  description: string,
) {
  const principal = describePrincipal(
    urn,
    new Map(),
    memberByUrn,
    audienceByUrn,
  );
  return {
    label: principal.label,
    value: urn,
    description,
    disabled: true,
  };
}

function availableAudienceOptions(
  audienceType: PluginAudienceKind,
  audiences: PluginAudience[],
  disabled: boolean,
) {
  return audiences
    .filter((audience) => audience.kind === audienceType)
    .map((audience) => ({
      label: audience.displayName,
      value: audience.principalUrn,
      description: memberCountDescription(audience.memberCount),
      disabled,
    }));
}

function unavailableAudienceOptions(
  audienceType: PluginAudienceKind,
  selected: string[],
  audienceByUrn: Map<string, PluginAudience>,
  memberByUrn: Map<string, AccessMember>,
) {
  return selected
    .filter(
      (urn) =>
        audienceKindForPrincipal(urn, audienceByUrn) === audienceType &&
        !audienceByUrn.has(urn),
    )
    .map((urn) =>
      existingAssignmentOption(
        urn,
        audienceByUrn,
        memberByUrn,
        "Unavailable. Remove this assignment to stop using it.",
      ),
    );
}

type AudienceOptionsSettings = {
  // Leave out the Everyone audience, for callers that already have one.
  excludeEveryone?: boolean;
  // Show selected email: principals as ordinary people, for callers that let
  // the user type an address.
  typedEmails?: boolean;
};

// useAudienceOptions builds the grouped audience picker options (Everyone,
// roles, users, directory groups and attributes, with member counts) for a
// MultiSelect. Selected principals that no longer resolve are kept, disabled,
// so they can still be removed.
export function useAudienceOptions(
  selected: string[],
  {
    excludeEveryone = false,
    typedEmails = false,
  }: AudienceOptionsSettings = {},
): {
  groupedOptions: MultiSelectGroup[];
  audiencesQuery: ReturnType<typeof useAudiences>;
  audienceByUrn: Map<string, PluginAudience>;
  memberByUrn: Map<string, AccessMember>;
} {
  const audiencesQuery = useAudiences();
  const { data: membersData } = useMembers();
  const { data: audiencesData } = audiencesQuery;
  const audiences = useMemo(
    () => audiencesData?.audiences ?? [],
    [audiencesData?.audiences],
  );
  const members = useMemo(
    () => membersData?.members ?? [],
    [membersData?.members],
  );
  const memberByUrn = useMemo(() => memberMapByUrn(members), [members]);

  const audienceByUrn = useMemo(() => audienceMapByUrn(audiences), [audiences]);
  const canSelectAudiences =
    !audiencesQuery.isPending && !audiencesQuery.isError;
  const availableAudienceGroups = useMemo(
    () =>
      audienceGroups
        .filter((group) => !excludeEveryone || group.value !== "everyone")
        .map((group) => ({
          value: group.value,
          heading: group.heading,
          icon: group.icon,
          options: availableAudienceOptions(
            group.value,
            audiences,
            !canSelectAudiences,
          ),
        })),
    [audiences, canSelectAudiences, excludeEveryone],
  );
  const unavailableAudienceGroups = useMemo(
    () =>
      audienceGroups
        .filter((group) => !excludeEveryone || group.value !== "everyone")
        .map((group) => ({
          heading: group.heading,
          icon: group.icon,
          options: unavailableAudienceOptions(
            group.value,
            selected,
            audienceByUrn,
            memberByUrn,
          ),
        })),
    [audienceByUrn, memberByUrn, selected, excludeEveryone],
  );
  const userOptions = useMemo(
    () =>
      members.map((member) => ({
        label: member.email,
        value: member.principalUrn,
        description: member.name || undefined,
      })),
    [members],
  );
  const typedEmailOptions = useMemo(
    () =>
      typedEmails
        ? selected
            .filter((urn) => urn.startsWith(EMAIL_PREFIX))
            .map((urn) => ({
              label: urn.slice(EMAIL_PREFIX.length),
              value: urn,
            }))
        : [],
    [selected, typedEmails],
  );
  const unavailableUserOptions = useMemo(
    () =>
      selected
        .filter(
          (urn) =>
            isIndividualUserAssignmentPrincipal(urn) &&
            (!isIndividualMemberPrincipal(urn) || !memberByUrn.has(urn)) &&
            !(typedEmails && urn.startsWith(EMAIL_PREFIX)),
        )
        .map((urn) =>
          existingAssignmentOption(
            urn,
            audienceByUrn,
            memberByUrn,
            "Unavailable. Remove this assignment to stop using it.",
          ),
        ),
    [audienceByUrn, memberByUrn, selected, typedEmails],
  );
  const options = useMemo(
    () =>
      availableAudienceGroups
        .flatMap((group, index) => {
          const audienceGroup = {
            heading: group.heading,
            icon: group.icon,
            options: [
              ...group.options,
              ...unavailableAudienceGroups[index]!.options,
            ],
          };
          if (group.value !== "role") return [audienceGroup];
          return [
            audienceGroup,
            {
              heading: "Users",
              icon: principalIcon("user"),
              options: [
                ...typedEmailOptions,
                ...userOptions,
                ...unavailableUserOptions,
              ],
            },
          ];
        })
        .filter((group) => group.options.length > 0),
    [
      availableAudienceGroups,
      typedEmailOptions,
      unavailableAudienceGroups,
      unavailableUserOptions,
      userOptions,
    ],
  );
  const legacyOptions = useMemo(
    () =>
      selected
        .filter(
          (urn) =>
            !isIndividualUserAssignmentPrincipal(urn) &&
            !audienceKindForPrincipal(urn, audienceByUrn),
        )
        .map((urn) =>
          existingAssignmentOption(
            urn,
            audienceByUrn,
            memberByUrn,
            "Legacy assignment. Remove it to stop using this audience.",
          ),
        ),
    [audienceByUrn, memberByUrn, selected],
  );

  const groupedOptions = useMemo(
    () =>
      legacyOptions.length > 0
        ? [
            ...options,
            {
              heading: "Legacy assignments",
              options: legacyOptions,
            },
          ]
        : options,
    [legacyOptions, options],
  );

  return { groupedOptions, audiencesQuery, audienceByUrn, memberByUrn };
}
