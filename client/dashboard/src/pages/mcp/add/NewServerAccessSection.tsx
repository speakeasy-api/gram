import { Alert } from "@/components/ui/Alert";
import { Avatar, AvatarFallback } from "@/components/ui/Avatar";
import { MultiSelect } from "@/components/ui/MultiSelect";
import { Skeleton } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import { useUser } from "@/contexts/Auth";
import { PrincipalBadge } from "@/pages/mcp/access/PrincipalBadge";
import { audienceIcon } from "@/pages/mcp/access/serverAudience";
import type { AudienceOption } from "@gram/client/models/components/audienceoption.js";
import { useAudienceOptions } from "@gram/client/react-query/audienceOptions.js";
import { useMemo, type JSX } from "react";
import type {
  NewServerAccessPicker,
  NewServerAccessRow,
} from "./newServerAccess";
import type { NewServerAccess } from "./useNewServerAccess";

const PICKERS: {
  picker: NewServerAccessPicker;
  title: string;
  help: string;
}[] = [
  {
    picker: "use",
    title: "Who can use it?",
    help: "Connect to it and call its tools.",
  },
  {
    picker: "view",
    title: "Who can view it?",
    help: "See it and read its settings, without connecting.",
  },
  {
    picker: "manage",
    title: "Who can manage it?",
    help: "Change its settings, credentials and who has access. Managing it does not include using it.",
  },
];

const GROUPS: { kind: AudienceOption["kind"]; heading: string }[] = [
  { kind: "role", heading: "Roles" },
  { kind: "user", heading: "People" },
  { kind: "agent", heading: "Agents" },
];

/**
 * Who will reach a server once it exists, shown before anything is created:
 * one box per level, each taking roles or people, so sharing with a role is as
 * easy as naming one person. Creating gives the creator Manage only; using it
 * is a choice they make by picking themselves under use. What already reaches
 * it from rules on every server sits below the boxes.
 */
export function NewServerAccessSection({
  access,
  serverName,
  disabled,
  startsOff,
}: {
  access: NewServerAccess;
  serverName: string;
  disabled?: boolean;
  /**
   * When the server starts turned off: always, or only when its sign-in setup
   * can't be finished. Use takes effect once it is turned on.
   */
  startsOff?: "always" | "when-setup-is-unfinished";
}): JSX.Element {
  const user = useUser();
  const options = useAudienceOptions(undefined, undefined, {
    enabled: access.canShare,
    throwOnError: false,
  });
  const creatorName = `${user.displayName || user.email} (you)`;

  const groupsFor = useMemo(() => {
    const creator = {
      label: creatorName,
      value: access.creatorKey,
    };
    const all = (options.data?.options ?? []).filter(
      (option) => option.principalUrn !== access.creatorKey,
    );
    return (picker: NewServerAccessPicker) => {
      const creatorOption =
        picker === "manage"
          ? {
              ...creator,
              description: "You are creating it",
              disabled: true,
              locked: true,
            }
          : picker === "use" && access.blocked.connect
            ? {
                ...creator,
                description:
                  "A rule in your organization blocks you from connecting to MCP servers in this project.",
                disabled: true,
              }
            : creator;
      if (!access.canShare)
        return [{ heading: "People", options: [creatorOption] }];
      const covered = new Map(
        access.agentPicker.alreadyReaches.map(
          (entry) => [entry.principalUrn, entry.reason] as const,
        ),
      );
      return GROUPS.filter(
        (group) =>
          group.kind !== "agent" || (picker === "use" && access.agentsOffered),
      )
        .map((group) => ({
          heading: group.heading,
          icon: audienceIcon(group.kind),
          options: [
            ...(group.kind === "user" && picker !== "view"
              ? [creatorOption]
              : []),
            ...all
              .filter((option) => option.kind === group.kind)
              .map((option) => {
                const blocked = access.agentPicker.blockedReason(
                  option.principalUrn,
                );
                const reason = blocked ?? covered.get(option.principalUrn);
                return {
                  label: option.displayName,
                  value: option.principalUrn,
                  description: reason ?? option.description,
                  disabled: reason !== undefined,
                };
              }),
          ],
        }))
        .filter((group) => group.options.length > 0);
    };
  }, [
    options.data?.options,
    access.canShare,
    access.creatorKey,
    access.blocked.connect,
    access.agentPicker,
    access.agentsOffered,
    creatorName,
  ]);

  if (access.blocked.manage) {
    return (
      <Alert variant="error" dismissible={false} title="You can't create it">
        A rule in your organization blocks you from managing MCP servers in this
        project, and you would manage the one you create. Ask an org admin to
        lift the block.
      </Alert>
    );
  }

  const already =
    access.everyServerRules.length + access.everyServerAgents.length;

  return (
    <div className="border-border space-y-5 border p-4">
      <div>
        <h3 className="text-sm font-medium">Access</h3>
        <Text small muted>
          Who can reach {serverName} through Speakeasy once it is created.
          {startsOff === "always"
            ? " It starts turned off, so nobody can connect until it is turned on."
            : startsOff === "when-setup-is-unfinished"
              ? " If its sign-in setup can't be finished, it starts turned off, and nobody can connect until it is turned on."
              : ""}{" "}
          You can change this later on its Team access tab.
        </Text>
      </div>

      {access.status === "loading" ? (
        <Skeleton label="Loading access" className="h-24 w-full" />
      ) : (
        <>
          {PICKERS.filter(
            ({ picker }) => access.canShare || picker !== "view",
          ).map(({ picker, title, help }) => (
            <div key={picker} className="space-y-2">
              <div>
                <span className="text-sm font-medium">{title}</span>
                <Text small muted>
                  {help}
                </Text>
              </div>
              <MultiSelect
                options={groupsFor(picker)}
                value={
                  picker === "manage"
                    ? [access.creatorKey, ...access.picked.manage]
                    : access.picked[picker]
                }
                onValueChange={(value) => access.setPicked(picker, value)}
                disabled={disabled}
                // The form can sit in a dialog, which locks page scrolling and
                // swallows wheel events in a popover portalled outside it.
                modalPopover
                hideSelectAll
                // Opening above would cover the boxes it sits under.
                stayBelow
                placeholder={
                  access.canShare ? "Pick roles or people" : "Pick yourself"
                }
                popoverClassName="w-[var(--radix-popover-trigger-width)] min-w-0"
                aria-label={title}
              />
            </div>
          ))}
          {access.canShare ? (
            <Text small muted>
              Prefer roles: access stays right as people join and leave.
              {access.agentsOffered
                ? " An agent can only connect where its owner can."
                : ""}
            </Text>
          ) : (
            <Text small muted>
              Only an org admin can share a server with roles or other people.
              Ask one to add them from its Team access tab once it is created.
            </Text>
          )}
          {access.canShare && options.isError ? (
            <Text small muted>
              The list of people and roles could not be loaded, so only you can
              be picked.
            </Text>
          ) : null}

          {already > 0 ? (
            <div className="border-border space-y-1 border-t pt-4">
              <p className="text-muted-foreground font-mono text-xs tracking-wider uppercase">
                Already has access
              </p>
              <div className="divide-border divide-y">
                {access.everyServerRules.map((row) => (
                  <Row
                    key={row.key}
                    row={row}
                    note={
                      row.narrowed
                        ? "From a rule on every server, for some of its tools"
                        : "From a rule on every server"
                    }
                  />
                ))}
                {access.everyServerAgents.length > 0 ? (
                  <EveryServerAgents agents={access.everyServerAgents} />
                ) : null}
              </div>
            </div>
          ) : null}
        </>
      )}

      {access.status === "failed" ? (
        <Text small muted>
          The rules on every server in this project could not be loaded, so they
          are not shown here.
        </Text>
      ) : null}

      {access.nobodyCanConnect ? (
        <Alert
          variant="warning"
          dismissible={false}
          title="Nobody can connect to it yet"
        >
          It will be created, but no person or agent will be able to connect to
          it. Managing or viewing it does not include connecting.{" "}
          {access.blocked.connect
            ? access.canShare
              ? "Pick a role under Who can use it if anyone should."
              : "Ask an admin to share it if anyone should."
            : access.canShare
              ? "Pick yourself or a role under Who can use it, if anyone should."
              : "Pick yourself under Who can use it if you should, or ask an admin to share it."}
        </Alert>
      ) : null}
    </div>
  );
}

const NAMED_AGENTS = 3;

/**
 * Agents set up to use every server in the project, named in one line rather
 * than as rows: the rule is part of each agent's own setup, and an agent still
 * reaches only what its owner can.
 */
function EveryServerAgents({
  agents,
}: {
  agents: NewServerAccessRow[];
}): JSX.Element {
  const names = agents.map((agent) =>
    agent.narrowed ? `${agent.name} (some tools)` : agent.name,
  );
  const shown = names.slice(0, NAMED_AGENTS);
  const more = names.length - shown.length;
  const list =
    more > 0
      ? `${shown.join(", ")} and ${more} more`
      : shown.length > 1
        ? `${shown.slice(0, -1).join(", ")} and ${shown[shown.length - 1]}`
        : shown[0];
  return (
    <div className="py-2">
      <div className="flex items-center gap-2">
        <span className="text-sm font-medium" title={names.join(", ")}>
          {list}
        </span>
        <PrincipalBadge kind="agent" />
      </div>
      <Text small muted>
        {agents.length === 1 ? "This agent is" : "These agents are"} set up to
        use every server in this project, so this one too, but only where{" "}
        {agents.length === 1 ? "its owner" : "each one's owner"} can connect.
      </Text>
    </div>
  );
}

function Row({
  row,
  note,
}: {
  row: NewServerAccessRow;
  note: string;
}): JSX.Element {
  return (
    <div className="flex items-center justify-between gap-4 py-2">
      <div className="flex min-w-0 items-center gap-3">
        <Avatar className="h-7 w-7">
          <AvatarFallback className="text-xs">
            {row.name
              .split(" ")
              .map((part) => part[0])
              .join("")
              .slice(0, 2)
              .toUpperCase()}
          </AvatarFallback>
        </Avatar>
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <span className="truncate text-sm font-medium">{row.name}</span>
            <PrincipalBadge kind={row.kind} />
          </div>
          <Text small muted>
            {note}
          </Text>
        </div>
      </div>
      <Text small>{row.level}</Text>
    </div>
  );
}
