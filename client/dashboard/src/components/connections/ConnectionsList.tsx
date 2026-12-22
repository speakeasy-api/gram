import { useSessionAgents } from "@/hooks/useSessionAgents";
import { AgentIcon } from "@/components/agent-link";
import { ActingPrincipal } from "@/components/ui/ActingPrincipal";
import { IdentityLink } from "@/components/identity-link";
import { useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { ChevronRight } from "lucide-react";

import {
  CONNECTION_GROUPING_LABELS,
  connectionGroupSummary,
  groupAttentionState,
  groupConnections,
  groupUpstreams,
  splitByActivity,
  type ConnectionGroup,
  type ConnectionGrouping,
} from "@/components/connections/groupConnections";
import { ClientCredentialBadge } from "@/components/sessions/ClientCredentialBadge";
import { ClientDetailSheet } from "@/components/sessions/ClientDetailSheet";
import { RevokeClientDialog } from "@/components/sessions/RevokeClientDialog";
import { RevokeSessionDialog } from "@/components/sessions/RevokeSessionDialog";
import { RevokeSessionsDialog } from "@/components/sessions/RevokeSessionsDialog";
import {
  WorkloadIcon,
  WorkloadSessionBadge,
} from "@/components/sessions/WorkloadSession";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/Avatar";
import { Icon } from "@/components/ui/Icon";
import { MoreActions } from "@/components/ui/MoreActions";
import { Text } from "@/components/ui/Text";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import {
  CONNECTION_STATE_PRESENTATION,
  connectionActivityLabel,
  connectionDeadlineLabel,
  connectionState,
  type ConnectionState,
} from "@/lib/connection-state";
import { getInitials } from "@/lib/initials";
import { providerLabel } from "@/lib/provider-label";
import { subjectLabel } from "@/lib/user-session-status";
import { cn } from "@/lib/utils";
import { AgentProviderIcon } from "@/components/agent-providers/AgentProviderIcon";
import { KillswitchUserStatusIcon } from "@/components/killswitch/KillswitchUserStatusIcon";
import { useIdentityHrefBuilder } from "@/lib/useIdentityHref";
import {
  canonicalUserId,
  killswitchCreateHref,
  useKillswitchUserBadges,
} from "@/components/killswitch/KillswitchUserStatus";
import type { KillswitchUserBadge } from "@gram/client/models/components/killswitchuserbadge.js";
import type { KillswitchCapabilityKey } from "@gram/client/models/components/killswitchcapabilitykey.js";

import type { UserSession } from "@gram/client/models/components/usersession.js";
import type { UserSessionClient } from "@gram/client/models/components/usersessionclient.js";

/**
 * Shared by the header, every group row, and every sub-row, so the whole tree
 * reads as one table however deep a branch is opened.
 *
 * Every track is sized explicitly rather than by `auto`. The header and each row
 * are separate grid containers, so an `auto` track resolves against whatever
 * that one container holds — "Connections" in the header and "3 connections" in
 * a row measure differently, and the columns drift apart. Only one track flexes,
 * and it sits ahead of nothing that has to align.
 */
const CONNECTION_ROW_GRID =
  "grid min-w-0 flex-1 items-center gap-x-4 text-left grid-cols-[0.875rem_1.5rem_minmax(0,1fr)] sm:grid-cols-[0.875rem_1.5rem_minmax(0,1fr)_10.5rem_11.5rem_7rem]";

/** Padding and gutter the header shares with every row, for the same reason. */
const CONNECTION_ROW_FRAME = "flex items-center gap-4 pr-3 pl-2";

/**
 * Width of the trailing actions slot, reserved on the header and on every row
 * including those with no actions — the grid beside it is `flex-1`, so a row
 * that dropped the slot would hand the extra width to its flexible column and
 * push everything after it out of line.
 */
const CONNECTION_ACTIONS_SLOT = "flex w-6 shrink-0 justify-end";

/**
 * How often the list re-reads the clock.
 *
 * Every reading on a row is time-derived — the state word, the activity phrase,
 * the recency order, and which of the two tables a row belongs to. Computed once
 * at mount, a page left open keeps showing a connection as live long after it
 * went idle and keeps it above the inactive fold after it went dormant. A minute
 * is finer than the narrowest window any of those thresholds uses.
 */
const CLOCK_TICK_MS = 60_000;

function useNow(): number {
  const [now, setNow] = useState(() => Date.now());

  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), CLOCK_TICK_MS);
    return () => clearInterval(timer);
  }, []);

  return now;
}

/** What a sub-row stands for, given what its parent row stands for. */
export type ConnectionKillswitchContext = {
  capabilityKey: KillswitchCapabilityKey;
  originatingMcpServerId?: string;
};

type PersonKillswitch = {
  badge?: KillswitchUserBadge;
  unavailable: boolean;
  createHref: string;
  /** The person's access tab, where their killswitches are listed and lifted. */
  accessHref: string;
};

const CHILD_OF: Record<ConnectionGrouping, "agent" | "person"> = {
  subject: "agent",
  issuer: "person",
  provider: "person",
  client: "person",
};

/**
 * The state read at a glance, before the word beside it is read at all. A
 * roster is scanned for the one row that is wrong, and a colour carries that
 * faster than text — green live, red spent, amber about to be, grey dormant.
 */
function StatusDot({ state }: { state: ConnectionState }): JSX.Element {
  return (
    <span
      className={cn(
        "size-1.5 shrink-0 rounded-full",
        CONNECTION_STATE_PRESENTATION[state].dotClass,
      )}
    />
  );
}

/**
 * The providers this group's subject holds tokens for, named.
 *
 * Kept to a tooltip and a count rather than a column: on a roster the question
 * is who has access and whether it is healthy, and giving providers a column of
 * their own put them at nearly the weight of the person's name.
 */
function providerNames(group: ConnectionGroup): string[] {
  return groupUpstreams(group).map((upstream) =>
    providerLabel(upstream.issuerSlug),
  );
}

function personKillswitch(
  subjectUrn: string,
  context: ConnectionKillswitchContext | undefined,
  badges: ReadonlyMap<string, KillswitchUserBadge>,
  unavailableUserIds: ReadonlySet<string>,
  identityAccessHref: (userId: string) => string | null,
): PersonKillswitch | undefined {
  const userId = canonicalUserId(subjectUrn);
  if (!userId || !context) return undefined;
  // Killswitches are read and created on the person's own page, so a reader
  // who cannot open it has no killswitch affordance here either.
  const accessHref = identityAccessHref(userId);
  if (!accessHref) return undefined;
  return {
    badge: badges.get(userId),
    unavailable: unavailableUserIds.has(userId),
    accessHref,
    createHref: killswitchCreateHref(accessHref, {
      capabilityKey: context.capabilityKey,
      originatingMcpServerId: context.originatingMcpServerId,
    }),
  };
}

function ConnectionRowActions({
  session,
  canRevoke,
  killswitch,
  onOpenKillswitch,
  onRevoked,
}: {
  session: UserSession;
  canRevoke: boolean;
  killswitch?: PersonKillswitch;
  onOpenKillswitch: (href: string) => void;
  onRevoked: () => void;
}): JSX.Element | null {
  const [confirmOpen, setConfirmOpen] = useState(false);

  const actions = [
    ...(killswitch
      ? [
          {
            label: "View killswitches",
            onClick: () => onOpenKillswitch(killswitch.accessHref),
          },
          {
            label: "New killswitch…",
            onClick: () => onOpenKillswitch(killswitch.createHref),
          },
        ]
      : []),
    ...(canRevoke
      ? [
          {
            label: "Revoke connection",
            destructive: true,
            onClick: () => setConfirmOpen(true),
          },
        ]
      : []),
  ];
  if (actions.length === 0) return null;

  return (
    <>
      <MoreActions
        actions={actions}
        triggerAriaLabel={`Actions for ${subjectLabel(session)}`}
      />
      {canRevoke && (
        <RevokeSessionDialog
          session={session}
          open={confirmOpen}
          onOpenChange={setConfirmOpen}
          onRevoked={onRevoked}
        />
      )}
    </>
  );
}

/**
 * The face of whatever the row names: a person always gets their avatar, a
 * client always gets its product mark. The icon is the fastest way to tell what
 * kind of node a row is, so it leads every row at either level of the tree.
 */
function PersonIcon({
  label,
  photoUrl,
}: {
  label: string;
  photoUrl?: string;
}): JSX.Element {
  return (
    <Avatar className="size-6 shrink-0">
      {photoUrl ? <AvatarImage src={photoUrl} alt={label} /> : null}
      <AvatarFallback className="text-[9px] font-semibold">
        {getInitials(label)}
      </AvatarFallback>
    </Avatar>
  );
}

function ClientIcon({ label }: { label: string }): JSX.Element {
  return (
    <AgentProviderIcon
      source={label}
      className="text-muted-foreground size-5 shrink-0"
    />
  );
}

function GroupIcon({
  group,
  grouping,
}: {
  group: ConnectionGroup;
  grouping: ConnectionGrouping;
}): JSX.Element {
  // An agent-identity row names itself through `ActingPrincipal`, which draws
  // the agent's own face. A mark in this slot as well put two faces on one
  // row, which reads as two actors.
  if (group.identity?.agentId) return <span className="size-6 shrink-0" />;
  if (group.workload) return <WorkloadIcon />;
  if (grouping === "subject" && group.sessions[0]?.subjectType === "agent") {
    return <AgentIcon />;
  }
  if (group.identity) {
    return (
      <PersonIcon label={group.label} photoUrl={group.identity.photoUrl} />
    );
  }
  if (group.client) return <ClientIcon label={group.label} />;
  // An MCP server group has no identity or registration behind it, but it is
  // the identity page's default grouping — an empty cell on every row there
  // reads as a failed avatar rather than as a deliberate blank.
  if (grouping === "issuer") {
    return (
      <span className="bg-muted/50 flex size-6 shrink-0 items-center justify-center">
        <Icon name="server" className="text-muted-foreground size-3.5" />
      </span>
    );
  }

  // Provider groups have neither an identity nor a registration to show, but
  // the cell still has to be occupied or every column after it shifts left.
  return <span className="size-6 shrink-0" />;
}

function SubRowIcon({
  session,
  label,
  childIsPerson,
}: {
  session: UserSession;
  label: string;
  childIsPerson: boolean;
}): JSX.Element {
  if (!childIsPerson) return <ClientIcon label={label} />;
  if (session.workload) return <WorkloadIcon />;
  // An agent subject is not a person. Under issuer, provider or client
  // grouping the children are subjects, and an agent landed here with a
  // person's avatar and initials struck from its own name.
  if (session.subjectUrn.startsWith("agent:")) {
    return (
      <span className="text-muted-foreground flex size-6 items-center justify-center">
        <AgentIcon />
      </span>
    );
  }
  return (
    <PersonIcon label={label} photoUrl={session.subjectPhotoUrl ?? undefined} />
  );
}

/**
 * One connection, rendered on the same grid as the row it hangs off.
 *
 * The indent comes from leaving the chevron and icon cells empty and hanging a
 * hairline off the name column: the child's own icon then starts where its
 * parent's name does, and every column to the right stays in line. Indenting the
 * whole row instead — a padded container — would have shifted health, activity
 * and status out of their columns, which is the thing that makes a tree stop
 * reading as a table.
 */
function ConnectionSubRow({
  session,
  grouping,
  now,
  actions,
  killswitch,
}: {
  session: UserSession;
  grouping: ConnectionGrouping;
  now: number;
  actions?: React.ReactNode;
  killswitch?: PersonKillswitch;
}): JSX.Element {
  const state = connectionState(session, now);
  const presentation = CONNECTION_STATE_PRESENTATION[state];
  const childIsPerson = CHILD_OF[grouping] === "person";
  const label = childIsPerson
    ? subjectLabel(session)
    : (session.clientName ?? "Unknown agent");

  // A person's providers are a property of the person, not of each client they
  // connect through, so they belong on the parent row under person grouping and
  // on the sub-rows — one per person — under client grouping.
  const providers =
    grouping === "client"
      ? [
          ...new Set(
            (session.upstreams ?? []).map((upstream) =>
              providerLabel(upstream.issuerSlug),
            ),
          ),
        ]
      : [];

  return (
    // Hover has to be darker than the recessed ground the sub-rows sit on, or
    // pointing at one lightens it back towards the parent's white.
    <div className={cn(CONNECTION_ROW_FRAME, "hover:bg-muted/70 py-2")}>
      <div className={CONNECTION_ROW_GRID}>
        <span />
        <span />

        <span className="border-border flex min-w-0 items-center gap-2 border-l pl-3">
          <SubRowIcon
            session={session}
            label={label}
            childIsPerson={childIsPerson}
          />
          <span className="text-foreground truncate text-sm">{label}</span>
          {childIsPerson && session.workload ? (
            <WorkloadSessionBadge workload={session.workload} />
          ) : null}
          {childIsPerson && killswitch ? (
            <KillswitchUserStatusIcon
              badge={killswitch.badge}
              unavailable={killswitch.unavailable}
              href={killswitch.accessHref}
            />
          ) : null}
          {/* Only where the row names an agent. A sub-row names a person under
              provider and agent grouping alike, and a person has no credential
              of their own. */}
          {childIsPerson ? null : (
            <ClientCredentialBadge
              kind={session.clientCredentialKind}
              declaredMethod={session.clientTokenEndpointAuthMethod}
            />
          )}
        </span>

        <SimpleTooltip tooltip={connectionDeadlineLabel(session, now)}>
          <span className="text-muted-foreground hidden truncate text-xs sm:block">
            {connectionActivityLabel(session.lastUsedAt)}
          </span>
        </SimpleTooltip>

        <span className="text-muted-foreground hidden truncate text-xs sm:block">
          {providers.join(", ")}
        </span>

        <span
          className={cn(
            "hidden items-center gap-2 truncate text-xs sm:flex",
            presentation.toneClass,
          )}
        >
          <StatusDot state={state} />
          {presentation.label}
        </span>
      </div>

      <span className={CONNECTION_ACTIONS_SLOT}>{actions}</span>
    </div>
  );
}

/**
 * One collapsed line per group, expanding into its connections.
 *
 * The page is a graph read one hop at a time: a row names a node, and opening it
 * shows the nodes on the other side of its edges — a person's clients, a
 * client's people. Collapsed by default because an admin scans for whoever has a
 * problem and only then wants the detail; a card per person made twenty
 * employees an unscrollable page.
 */
function ConnectionGroupRow({
  group,
  grouping,
  now,
  canRevoke,
  canViewRegistrations,
  onRevoked,
  project,
  killswitchContext,
  killswitchBadges,
  killswitchUnavailableUserIds,
  identityAccessHref,
  expanded,
  onExpandedChange,
  onOpenKillswitch,
}: {
  group: ConnectionGroup;
  grouping: ConnectionGrouping;
  /** Ticking clock, so a row's state ages with the page rather than freezing. */
  now: number;
  /** Project the registrations belong to; see the list's own prop. */
  project?: { slug: string; id: string };
  canRevoke: boolean;
  canViewRegistrations: boolean;
  onRevoked: () => void;
  killswitchContext?: ConnectionKillswitchContext;
  killswitchBadges: ReadonlyMap<string, KillswitchUserBadge>;
  killswitchUnavailableUserIds: ReadonlySet<string>;
  identityAccessHref: (userId: string) => string | null;
  expanded: boolean;
  onExpandedChange: (expanded: boolean) => void;
  onOpenKillswitch: (href: string) => void;
}): JSX.Element {
  const [revokeAllOpen, setRevokeAllOpen] = useState(false);
  const [revokeClientOpen, setRevokeClientOpen] = useState(false);
  const [detailOpen, setDetailOpen] = useState(false);
  // The sheet runs a query hook of its own, so it is mounted on first open
  // rather than with the row — a long roster would otherwise stand up one per
  // registration. It stays mounted afterwards so closing still animates.
  const [detailMounted, setDetailMounted] = useState(false);

  const providers = grouping === "provider" ? [] : providerNames(group);
  const groupKillswitch =
    grouping === "subject"
      ? personKillswitch(
          group.key,
          killswitchContext,
          killswitchBadges,
          killswitchUnavailableUserIds,
          identityAccessHref,
        )
      : undefined;

  const actions = [
    // Reading a registration needs project read, which every viewer of this
    // list already holds, so this one is offered whether or not they can
    // revoke. It is the only action a read-only viewer gets, and without it
    // they would have no menu at all.
    ...(canViewRegistrations && group.clientId
      ? [
          {
            label: "View registration",
            onClick: () => {
              setDetailMounted(true);
              setDetailOpen(true);
            },
          },
        ]
      : []),
    ...(groupKillswitch
      ? [
          {
            label: "View killswitches",
            onClick: () => onOpenKillswitch(groupKillswitch.accessHref),
          },
          {
            label: "New killswitch…",
            onClick: () => onOpenKillswitch(groupKillswitch.createHref),
          },
        ]
      : []),
    ...(canRevoke && group.revocableIds.length > 0
      ? [
          {
            label: "Revoke all connections",
            destructive: true,
            onClick: () => setRevokeAllOpen(true),
          },
        ]
      : []),
    ...(canRevoke && group.client
      ? [
          {
            label: "Revoke registration",
            destructive: true,
            onClick: () => setRevokeClientOpen(true),
          },
        ]
      : []),
  ];

  const attention = groupAttentionState(group, now);

  // The accent flags the group on its worst connection, but the word only
  // appears when every connection agrees. A person with one dead credential and
  // two healthy ones is not "Needs re-auth" — stating it for the whole row
  // reads as a claim about all three. The accent still says look here, and
  // opening the row says which one.
  const unanimous =
    attention !== null &&
    group.sessions.length > 0 &&
    group.sessions.every(
      (session) => connectionState(session, now) === attention,
    );

  // The dot still shows on a mixed group, where the word does not: a colour
  // beside a row that also carries an accent reads as "something in here",
  // which is true, while the word would read as a claim about all of it. With
  // nothing wrong, the group states the plain fact — carrying traffic or not.
  const groupState: ConnectionState =
    attention ?? (group.liveCount > 0 ? "live" : "idle");
  const groupPresentation = CONNECTION_STATE_PRESENTATION[groupState];
  const showStateLabel = attention === null || unanimous;

  return (
    <div
      className={cn(
        // A hairline accent, and only when something is wrong. A healthy roster
        // stays completely quiet, so the eye lands on the exceptions.
        //
        // Bound to the same variables the status text uses, so the accent and
        // the word it stands for are the same colour in both themes. There is
        // no `border-l-default-warning` utility — only the `text-` ones are
        // declared — so the previous class silently rendered no accent at all.
        "border-l-2",
        attention === "needs_reauth" &&
          "border-l-[var(--text-default-destructive)]",
        attention === "expiring" && "border-l-[var(--text-default-warning)]",
        !attention && "border-l-transparent",
      )}
    >
      <div className={cn(CONNECTION_ROW_FRAME, "hover:bg-muted/30 py-2.5")}>
        {/* The toggle is the chevron, not the whole row. A row that is itself
            a button flattens the identity link inside it: assistive technology
            cannot reach the link, and Enter on it expands the row instead of
            opening the profile. The row still expands on a click anywhere that
            is not a control, so the mouse affordance is unchanged. */}
        <div
          onClick={(event) => {
            if (
              event.target instanceof Element &&
              event.target.closest("a,button")
            ) {
              return;
            }
            onExpandedChange(!expanded);
          }}
          className={cn(CONNECTION_ROW_GRID, "cursor-pointer text-left")}
        >
          <button
            type="button"
            aria-expanded={expanded}
            aria-label={`${expanded ? "Collapse" : "Expand"} ${group.label}`}
            onClick={() => onExpandedChange(!expanded)}
            className="focus-visible:ring-ring flex size-3.5 shrink-0 items-center justify-center rounded-xs focus-visible:ring-2 focus-visible:ring-offset-2 focus-visible:outline-none"
          >
            <ChevronRight
              className={cn(
                "text-muted-foreground size-3.5 shrink-0 transition-transform",
                expanded && "rotate-90",
              )}
            />
          </button>

          <GroupIcon group={group} grouping={grouping} />

          <span className="flex min-w-0 items-center gap-2">
            {group.identity?.agentId ? (
              // No authorizer: a UserSession carries its subject and nothing
              // about who approved it, so this names the agent alone rather
              // than guessing at a person.
              <ActingPrincipal
                agent={{ id: group.identity.agentId, name: group.label }}
                // The group is built from this project's own sessions, so the
                // agent is one the reader already reached.
                linked
                projectSlug={project?.slug}
                className="text-foreground text-sm font-medium"
              />
            ) : group.identity?.urn ? (
              <IdentityLink
                identifier={{ urn: group.identity.urn }}
                projectSlug={project?.slug}
                className="text-foreground truncate text-sm font-medium"
              >
                {group.label}
              </IdentityLink>
            ) : (
              <span className="text-foreground truncate text-sm font-medium">
                {group.label}
              </span>
            )}
            {groupKillswitch ? (
              <KillswitchUserStatusIcon
                badge={groupKillswitch.badge}
                unavailable={groupKillswitch.unavailable}
                href={groupKillswitch.accessHref}
              />
            ) : null}
            {group.workload ? (
              <WorkloadSessionBadge workload={group.workload} />
            ) : null}
            {/* Absent unless the row names a registration, which is what
                grouping by agent makes it. */}
            <ClientCredentialBadge
              kind={group.credentialKind}
              declaredMethod={group.declaredAuthMethod}
            />
          </span>

          <span className="text-muted-foreground hidden truncate text-xs sm:block">
            {connectionActivityLabel(
              group.lastUsedAt === null ? null : new Date(group.lastUsedAt),
            )}
          </span>

          <span className="text-muted-foreground hidden truncate text-xs tabular-nums sm:block">
            {connectionGroupSummary(group)}
            {providers.length > 0 ? (
              <SimpleTooltip tooltip={providers.join(", ")}>
                <span className="text-muted-foreground/70">
                  {" "}
                  · {providers.length} provider
                  {providers.length === 1 ? "" : "s"}
                </span>
              </SimpleTooltip>
            ) : grouping !== "provider" ? (
              // Said rather than left blank: reaching only native tools is a
              // real state, and an empty slot beside every other row's provider
              // count reads as data we failed to load. Short enough to survive
              // the column, with the sentence in the tooltip — spelled out it
              // truncated to "Speakeasy to…", which says nothing.
              <SimpleTooltip tooltip="Reaches Speakeasy-native tools only — this session holds no Authorization Server tokens.">
                <span className="text-muted-foreground/70">
                  {" "}
                  · no Authorization Servers
                </span>
              </SimpleTooltip>
            ) : null}
          </span>

          <span
            className={cn(
              "hidden items-center gap-2 truncate text-xs sm:flex",
              groupPresentation.toneClass,
            )}
          >
            <StatusDot state={groupState} />
            {showStateLabel ? groupPresentation.label : ""}
          </span>
        </div>

        <span className={CONNECTION_ACTIONS_SLOT}>
          {actions.length > 0 ? (
            <MoreActions
              actions={actions}
              triggerAriaLabel={`Actions for ${group.label}`}
            />
          ) : null}
        </span>
      </div>

      {expanded ? (
        // Recessed and fenced off at the top: the sub-rows share the parent's
        // columns, so without a ground of their own the first one reads as a
        // second line of the row it belongs to.
        <div className="bg-muted/40 border-border divide-border/60 divide-y border-t">
          {group.sessions.length === 0 ? (
            <div className="py-2 pr-3 pl-2">
              <span className="text-muted-foreground border-border ml-[2.5rem] border-l pl-3 text-xs">
                Registered but holds no connections.
              </span>
            </div>
          ) : null}

          {group.sessions.map((session) => {
            const sessionKillswitch =
              CHILD_OF[grouping] === "person"
                ? personKillswitch(
                    session.subjectUrn,
                    killswitchContext,
                    killswitchBadges,
                    killswitchUnavailableUserIds,
                    identityAccessHref,
                  )
                : undefined;
            const sessionCanRevoke =
              canRevoke && group.revocableIds.includes(session.id);
            return (
              <ConnectionSubRow
                key={session.id}
                session={session}
                grouping={grouping}
                now={now}
                killswitch={sessionKillswitch}
                actions={
                  sessionCanRevoke || sessionKillswitch ? (
                    <ConnectionRowActions
                      session={session}
                      canRevoke={sessionCanRevoke}
                      killswitch={sessionKillswitch}
                      onOpenKillswitch={onOpenKillswitch}
                      onRevoked={onRevoked}
                    />
                  ) : null
                }
              />
            );
          })}
        </div>
      ) : null}

      <RevokeSessionsDialog
        sessionIds={group.revocableIds}
        workload={group.workload}
        newKillswitchHref={groupKillswitch?.createHref}
        open={revokeAllOpen}
        onOpenChange={setRevokeAllOpen}
        onRevoked={onRevoked}
      />

      {group.client ? (
        <RevokeClientDialog
          client={group.client}
          open={revokeClientOpen}
          onOpenChange={setRevokeClientOpen}
          onRevoked={onRevoked}
        />
      ) : null}

      {/* The registration record is only handed to this list by the MCP server
          tab; elsewhere the sheet has nothing but the id and fetches the rest. */}
      {canViewRegistrations && group.clientId && detailMounted ? (
        <ClientDetailSheet
          clientId={group.clientId}
          client={group.client}
          project={project}
          open={detailOpen}
          onOpenChange={setDetailOpen}
        />
      ) : null}
    </div>
  );
}

/**
 * The connection surface, rendered identically wherever connections are shown —
 * organization-wide, scoped to one MCP server, or scoped to one person. The
 * scoping is the caller's job: this component only ever renders the sessions it
 * is handed, so the three surfaces cannot drift apart in how a connection reads.
 */
export function ConnectionsList({
  sessions: unresolvedSessions,
  grouping,
  canRevoke,
  canViewRegistrations = true,
  onRevoked,
  clients,
  project,
  bordered = true,
  killswitchContext,
  splitNeedsReauth = false,
}: {
  sessions: UserSession[];
  grouping: ConnectionGrouping;
  canRevoke: boolean;
  /**
   * Whether registration rows offer their detail sheet. Off for a listing that
   * spans projects: the sheet reads the registration through the working
   * project, which need not be the one it belongs to.
   */
  canViewRegistrations?: boolean;
  onRevoked: () => void;
  /**
   * Registrations for this scope. Used only by client grouping, to surface
   * registrations that hold no connections — invisible otherwise, since the
   * grouping is derived from sessions.
   */
  clients?: UserSessionClient[];
  /**
   * Project the registrations belong to, for a surface whose route carries no
   * project slug. The organization page is the one such caller: it chooses a
   * project through a filter, while the SDK would otherwise stamp requests with
   * the literal "default" and both the lookup and its refresh would miss.
   */
  project?: { slug: string; id: string };
  /**
   * Whether the table draws its own frame. Off for a caller that already
   * encloses it — a panel with its own border and heading — where a second box
   * inside the first reads as a table nested in a table.
   */
  bordered?: boolean;
  /** Enables user-only Killswitch status/actions on this sessions surface. */
  killswitchContext?: ConnectionKillswitchContext;
  /** Lists groups waiting for re-auth on their own, apart from unused ones. */
  splitNeedsReauth?: boolean;
}): JSX.Element {
  const sessions = useSessionAgents(unresolvedSessions);
  const now = useNow();
  const navigate = useNavigate();
  // The organization page picks its project through a filter, which neither
  // this route's path nor its requests carry, so the choice is handed to the
  // link builder rather than letting it fall back to the default project.
  const identityAccessHref = useIdentityHrefBuilder("access", project?.slug);
  const connectionAccessHref = (userId: string) =>
    identityAccessHref({ userId });
  const [expandedGroups, setExpandedGroups] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const { active, inactive } = useMemo(
    () =>
      splitByActivity(groupConnections(sessions, grouping, { clients, now })),
    [sessions, grouping, clients, now],
  );
  const allGroups = useMemo(() => [...active, ...inactive], [active, inactive]);
  const killswitchUserIds = useMemo(() => {
    const visibleSessions =
      grouping === "subject"
        ? sessions
        : allGroups
            .filter((group) => expandedGroups.has(`${grouping}:${group.key}`))
            .flatMap((group) => group.sessions);
    return visibleSessions.flatMap((session) => {
      const userId = canonicalUserId(session.subjectUrn);
      return userId ? [userId] : [];
    });
  }, [allGroups, expandedGroups, grouping, sessions]);
  const killswitch = useKillswitchUserBadges(
    killswitchUserIds,
    killswitchContext != null,
  );

  const rows = (groups: ConnectionGroup[]) => (
    <div className="divide-border divide-y">
      {groups.map((group) => {
        const expandedKey = `${grouping}:${group.key}`;
        return (
          <ConnectionGroupRow
            key={group.key}
            group={group}
            grouping={grouping}
            now={now}
            canRevoke={canRevoke}
            canViewRegistrations={canViewRegistrations}
            onRevoked={onRevoked}
            project={project}
            killswitchContext={
              killswitch.canAccess ? killswitchContext : undefined
            }
            killswitchBadges={killswitch.badges}
            killswitchUnavailableUserIds={killswitch.unavailableUserIds}
            identityAccessHref={connectionAccessHref}
            expanded={expandedGroups.has(expandedKey)}
            onExpandedChange={(expanded) =>
              setExpandedGroups((current) => {
                const next = new Set(current);
                if (expanded) next.add(expandedKey);
                else next.delete(expandedKey);
                return next;
              })
            }
            onOpenKillswitch={(href) => void navigate(href)}
          />
        );
      })}
    </div>
  );

  return (
    <div className="space-y-6">
      {killswitch.loader}
      {/* Header and rows share one box rather than the header floating above
          it: unenclosed, the column labels read as a caption hanging off the
          grouping control above them instead of as the top of this table. */}
      <div className={cn(bordered && "border-border border")}>
        {/* Fixed to the body row's height rather than padded to approximate it:
            a group row is `py-2.5` around a `size-6` icon, so 44px. The header
            has no icon, so equal padding would leave it visibly shorter. */}
        <div
          className={cn(CONNECTION_ROW_FRAME, "border-border h-11 border-b")}
        >
          <div className={cn(CONNECTION_ROW_GRID, "text-eyebrow")}>
            {/* The chevron and icon cells hold no label, but still have to be
                occupied or the header labels sit left of the columns they
                name. */}
            <span />
            <span />
            <span>{CONNECTION_GROUPING_LABELS[grouping]}</span>
            <span className="hidden sm:block">Last used</span>
            <span className="hidden sm:block">Connections</span>
            <span className="hidden sm:block">Status</span>
          </div>
          <span className={CONNECTION_ACTIONS_SLOT} />
        </div>

        {active.length > 0 ? (
          rows(active)
        ) : (
          <Text small muted className="block px-2 py-3">
            Nothing has connected in the last week.
          </Text>
        )}
      </div>

      {/* Separated rather than filtered out: these still hold credentials worth
          revoking, and burying them behind a toggle is how a dead grant sits
          unnoticed for a year. Dimmed so they read as a footnote to the roster
          above rather than as more of it. */}
      {splitNeedsReauth ? (
        <InactiveSplit
          inactive={inactive}
          now={now}
          bordered={bordered}
          rows={rows}
        />
      ) : inactive.length > 0 ? (
        <div className="space-y-2 opacity-70">
          <InactiveHeading
            title="Inactive"
            description="Unused for over a week, or no longer usable."
          />
          {/* No column header of its own — the labels above still apply, and
              repeating them would make this read as a second table rather than
              the tail of the first. */}
          <div className={cn(bordered && "border-border border")}>
            {rows(inactive)}
          </div>
        </div>
      ) : null}
    </div>
  );
}

/** Titles a group of unused rows, with what puts a row there beneath it. */
function InactiveHeading({
  title,
  description,
}: {
  title: string;
  description?: string;
}): JSX.Element {
  return (
    <div className="space-y-1 px-2">
      <p className="text-eyebrow">{title}</p>
      {description ? (
        <Text small muted className="block">
          {description}
        </Text>
      ) : null}
    </div>
  );
}

/** Waiting for re-auth, then everything else that is not in use. */
function InactiveSplit({
  inactive,
  now,
  bordered,
  rows,
}: {
  inactive: ConnectionGroup[];
  now: number;
  bordered: boolean;
  rows: (groups: ConnectionGroup[]) => JSX.Element;
}): JSX.Element {
  const needsReauth: ConnectionGroup[] = [];
  const rest: ConnectionGroup[] = [];
  for (const group of inactive) {
    (groupAttentionState(group, now) === "needs_reauth"
      ? needsReauth
      : rest
    ).push(group);
  }
  // The count above includes sessions still signed in whose service sign-in lapsed.
  const anyCounted = needsReauth.some((group) =>
    group.sessions.some(
      (session) =>
        !session.revokedAt && session.refreshExpiresAt.getTime() > now,
    ),
  );
  const anyRevoked = rest.some((group) =>
    group.sessions.some(
      (session) => connectionState(session, now) === "revoked",
    ),
  );
  return (
    <>
      {needsReauth.length > 0 ? (
        <div className="space-y-2">
          <InactiveHeading
            title="Needs re-auth"
            description={anyCounted ? undefined : "Not counted as active."}
          />
          <div className={cn(bordered && "border-border border")}>
            {rows(needsReauth)}
          </div>
        </div>
      ) : null}
      {rest.length > 0 ? (
        <div className="space-y-2 opacity-70">
          <InactiveHeading
            title="Inactive"
            description={
              anyRevoked
                ? "Not used in the last week, or revoked."
                : "Not used in the last week."
            }
          />
          <div className={cn(bordered && "border-border border")}>
            {rows(rest)}
          </div>
        </div>
      ) : null}
    </>
  );
}
