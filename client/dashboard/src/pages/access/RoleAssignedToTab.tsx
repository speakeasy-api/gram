import { InlineEmptyState } from "@/components/inline-empty-state";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/Avatar";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import { SearchBar } from "@/components/ui/SearchBar";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { Text } from "@/components/ui/Text";
import { pluralize } from "@/lib/format";
import { cn } from "@/lib/utils";
import { useOrgRoutes } from "@/routes";
import { Bot, Tag, Users } from "lucide-react";
import { useMemo, useState, type JSX, type ReactNode } from "react";
import { Link } from "react-router";

import { getSelectableMembers, isMemberLockedToRole } from "./changeRoleState";
import type { RoleDirectorySource } from "./directorySourcesForRole";

export interface AssignableMember {
  id: string;
  name: string;
  email: string;
  photoUrl?: string | null;
  roleIds: string[];
}

export interface AssignableAgent {
  id: string;
  name: string;
  lifecycle: string;
}

export interface DirectorySourcesState {
  sources: RoleDirectorySource[];
  isPending: boolean;
  isError: boolean;
  onRetry: () => void;
}

function HolderBlock({
  title,
  count,
  description,
  children,
}: {
  title: string;
  count: string;
  description: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="border-border bg-card flex min-w-0 flex-col border">
      <div className="border-border flex flex-wrap items-baseline gap-x-3 border-b px-4 py-3">
        <span className="font-medium">{title}</span>
        <Text muted small>
          {count}
        </Text>
        <Text muted small className="basis-full">
          {description}
        </Text>
      </div>
      {children}
    </div>
  );
}

function initials(name: string): string {
  return name
    .split(" ")
    .map((n) => n[0])
    .join("")
    .toUpperCase()
    .slice(0, 2);
}

/**
 * The 5th top-level tab ("Assigned to"): shows People (or directory mappings
 * under SCIM) alongside Agents, side by side on wide screens and stacked on
 * narrow ones.
 */
export function RoleAssignedToTab({
  scimEnabled,
  editingRole,
  isEditing,
  members,
  selectedMembers,
  onToggleMember,
  onToggleAllMembers,
  agents,
  selectedAgents,
  onToggleAgent,
  directorySources,
}: {
  scimEnabled: boolean;
  editingRole?: { id: string; name: string; principalUrn: string } | null;
  isEditing: boolean;
  members: AssignableMember[];
  selectedMembers: Set<string>;
  onToggleMember: (memberId: string) => void;
  onToggleAllMembers: () => void;
  agents: AssignableAgent[];
  selectedAgents: Set<string>;
  onToggleAgent: (agentId: string) => void;
  directorySources?: DirectorySourcesState;
}): JSX.Element {
  const [peopleQuery, setPeopleQuery] = useState("");
  const orgRoutes = useOrgRoutes();
  const mappingsHref = orgRoutes.identity.href();

  const filteredMembers = useMemo(() => {
    const q = peopleQuery.trim().toLowerCase();
    if (!q) return members;
    return members.filter(
      (m) =>
        m.name.toLowerCase().includes(q) || m.email.toLowerCase().includes(q),
    );
  }, [members, peopleQuery]);

  const selectableMembers = useMemo(
    () => getSelectableMembers(members, isEditing, editingRole?.id),
    [members, isEditing, editingRole?.id],
  );
  const allSelected =
    selectableMembers.length > 0 &&
    selectableMembers.every((m) => selectedMembers.has(m.id));
  const someSelected =
    !allSelected && selectableMembers.some((m) => selectedMembers.has(m.id));

  const directoryCountLabel = useMemo(() => {
    if (!editingRole) return "After creation";
    const sources = directorySources?.sources ?? [];
    if (sources.length === 0) return "No groups";
    const totalUsers = sources.reduce(
      (sum, s) => sum + (s.memberCount ?? 0),
      0,
    );
    const groupPart = pluralize(sources.length, "group");
    return totalUsers > 0
      ? `${groupPart} · ${totalUsers} ${totalUsers === 1 ? "person" : "people"}`
      : groupPart;
  }, [editingRole, directorySources?.sources]);

  const agentsCountLabel =
    agents.length > 0
      ? `${selectedAgents.size} of ${agents.length} selected`
      : "0 selected";

  return (
    <div className="grid items-start gap-4 lg:grid-cols-2">
      {scimEnabled ? (
        <HolderBlock
          title="People, from your directory"
          count={directoryCountLabel}
          description={
            editingRole && (directorySources?.sources.length ?? 0) > 0
              ? "Directory sync decides who has this role. Change mappings on IDP and SSO."
              : "Directory sync decides who has this role."
          }
        >
          {!editingRole ? (
            <div className="p-4">
              <Text muted small>
                Once the role is created, you can map a directory group or
                attribute value to it on{" "}
                <Link
                  to={mappingsHref}
                  className="decoration-border hover:decoration-foreground underline underline-offset-4"
                >
                  IDP and SSO
                </Link>
                .
              </Text>
            </div>
          ) : directorySources?.isPending ? (
            <div className="p-4">
              <SkeletonTable />
            </div>
          ) : directorySources?.isError ? (
            <div className="p-4">
              <InlineEmptyState
                icon="triangle-alert"
                orientation="horizontal"
                heading="Couldn't load directory mappings"
                action={
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={directorySources.onRetry}
                  >
                    <Button.Text>Retry</Button.Text>
                  </Button>
                }
              />
            </div>
          ) : (directorySources?.sources.length ?? 0) > 0 ? (
            <>
              <ul className="divide-border divide-y">
                {directorySources!.sources.map((source) => (
                  <li
                    key={source.key}
                    className="flex items-center gap-3 px-4 py-2.5 text-sm"
                  >
                    {source.kind === "group" ? (
                      <Users
                        aria-hidden="true"
                        className="text-muted-foreground size-4 shrink-0"
                      />
                    ) : (
                      <Tag
                        aria-hidden="true"
                        className="text-muted-foreground size-4 shrink-0"
                      />
                    )}
                    <span className="min-w-0 flex-1 truncate font-medium">
                      {source.label}
                    </span>
                    <Text muted small>
                      {source.kind === "group" ? "Group" : "Attribute"}
                    </Text>
                    <Text muted small className="w-20 text-right">
                      {source.memberCount === undefined
                        ? "—"
                        : pluralize(source.memberCount, "user")}
                    </Text>
                  </li>
                ))}
              </ul>
              <div className="border-border border-t px-4 py-2.5">
                <Button asChild variant="tertiary" size="sm">
                  <Link to={mappingsHref}>Manage on IDP and SSO →</Link>
                </Button>
              </div>
            </>
          ) : (
            <div className="p-4">
              <InlineEmptyState
                icon="users"
                orientation="horizontal"
                heading="No directory group gives out this role"
                action={
                  <Button asChild size="sm" variant="secondary">
                    <Link to={mappingsHref}>Map a group</Link>
                  </Button>
                }
              />
            </div>
          )}
        </HolderBlock>
      ) : (
        <HolderBlock
          title="People"
          count={`${selectedMembers.size} of ${members.length} selected`}
          description="Everyone ticked gets this role on top of their other roles."
        >
          <div className="border-border border-b px-4 py-2.5">
            <SearchBar
              value={peopleQuery}
              onChange={setPeopleQuery}
              placeholder="Search people"
              className="w-full"
            />
          </div>
          {members.length === 0 ? (
            <div className="px-4 py-6 text-center">
              <Text muted small>
                No members in this organization yet.
              </Text>
            </div>
          ) : (
            <div className="divide-border max-h-96 divide-y overflow-y-auto">
              {!peopleQuery && (
                <label className="bg-muted/60 flex cursor-pointer items-center gap-3 px-4 py-2">
                  <Checkbox
                    checked={
                      allSelected
                        ? true
                        : someSelected
                          ? "indeterminate"
                          : false
                    }
                    onCheckedChange={() => onToggleAllMembers()}
                  />
                  <Text
                    variant="body"
                    className="text-muted-foreground text-sm font-medium"
                  >
                    Select all
                  </Text>
                </label>
              )}
              {filteredMembers.length === 0 ? (
                <div className="px-4 py-6 text-center">
                  <Text muted small>
                    No people match &ldquo;{peopleQuery}&rdquo;.
                  </Text>
                </div>
              ) : (
                filteredMembers.map((member) => {
                  const alreadyHasRole = isMemberLockedToRole(
                    isEditing,
                    editingRole?.id,
                    member.roleIds,
                  );
                  return (
                    <label
                      key={member.id}
                      className={cn(
                        "hover:bg-muted/50 flex cursor-pointer items-center gap-3 px-4 py-2",
                        alreadyHasRole && "cursor-default opacity-50",
                      )}
                    >
                      <Checkbox
                        checked={
                          alreadyHasRole || selectedMembers.has(member.id)
                        }
                        disabled={alreadyHasRole}
                        onCheckedChange={() => {
                          if (!alreadyHasRole) onToggleMember(member.id);
                        }}
                      />
                      <Avatar className="h-7 w-7">
                        {member.photoUrl && (
                          <AvatarImage
                            src={member.photoUrl}
                            alt={member.name}
                          />
                        )}
                        <AvatarFallback className="text-xs">
                          {initials(member.name)}
                        </AvatarFallback>
                      </Avatar>
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium">
                          {member.name}
                        </span>
                        <span className="text-muted-foreground block truncate text-xs">
                          {member.email}
                        </span>
                      </span>
                    </label>
                  );
                })
              )}
            </div>
          )}
        </HolderBlock>
      )}

      <HolderBlock
        title="Agents"
        count={agentsCountLabel}
        description="Agents are never synced from a directory, so they are always picked here. An agent never gets more than its owner can do."
      >
        {agents.length === 0 ? (
          <div className="px-4 py-6 text-center">
            <Text muted small>
              No agents in this organization yet.
            </Text>
          </div>
        ) : (
          <ul className="divide-border max-h-96 divide-y overflow-y-auto">
            {agents.map((agent) => (
              <li key={agent.id}>
                <label className="hover:bg-muted/50 flex cursor-pointer items-center gap-3 px-4 py-2">
                  <Checkbox
                    checked={selectedAgents.has(agent.id)}
                    onCheckedChange={() => onToggleAgent(agent.id)}
                  />
                  <Avatar className="h-7 w-7">
                    <AvatarFallback className="text-xs">
                      <Bot className="h-3.5 w-3.5" />
                    </AvatarFallback>
                  </Avatar>
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-sm font-medium">
                      {agent.name}
                    </span>
                    <span className="text-muted-foreground block truncate text-xs">
                      {agent.lifecycle === "active"
                        ? "Agent"
                        : `Agent · ${agent.lifecycle}`}
                    </span>
                  </span>
                </label>
              </li>
            ))}
          </ul>
        )}
      </HolderBlock>
    </div>
  );
}
