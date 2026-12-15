import { Alert } from "@/components/ui/Alert";
import { Text } from "@/components/ui/Text";
import { useOrganization, useProject } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { useRBAC } from "@/hooks/useRBAC";
import * as authz from "@/lib/authz.gen";
import { cn } from "@/lib/utils";
import { useRoutes } from "@/routes";
import { useListChats } from "@gram/client/react-query/listChats.js";
import { useQuery } from "@tanstack/react-query";
import { useState, type JSX } from "react";
import { Link } from "react-router";
import { isSignInFromThisSetup, type SignInRule } from "./claudeTagSignIn";
import type { SetupAgent } from "./setupInstructions";

/** How often the checks look again while something is still outstanding. */
const POLL_MS = 5000;

/** What the conversation list calls a conversation Claude Tag produced. */
const CLAUDE_TAG = "claude-tag";

/** The most rows one request returns, for conversations and for sign-ins. */
const PAGE = 100;

/** The most pages of sign-ins one look reads before it gives up until the next. */
const MAX_SIGN_IN_PAGES = 5;

/** How a check stands, which is the word and the dot beside it. */
type CheckStatus =
  | "checking"
  | "waiting"
  | "confirmed"
  | "no-access"
  | "not-checked"
  | "failed";

const STATUS: Record<
  CheckStatus,
  { label: string; dot: string; text: string }
> = {
  checking: {
    label: "Checking",
    dot: "bg-muted-foreground animate-pulse",
    text: "text-muted-foreground",
  },
  waiting: {
    label: "Waiting",
    dot: "bg-warning-default animate-pulse",
    text: "text-muted-foreground",
  },
  confirmed: {
    label: "Confirmed",
    dot: "bg-success-default",
    text: "text-default-success",
  },
  "no-access": {
    label: "No access",
    dot: "bg-muted-foreground",
    text: "text-muted-foreground",
  },
  "not-checked": {
    label: "Not checked",
    dot: "bg-muted-foreground",
    text: "text-muted-foreground",
  },
  failed: {
    label: "Couldn't check",
    dot: "bg-muted-foreground",
    text: "text-muted-foreground",
  },
};

/**
 * Whether the Claude Tag setup works, watched from Speakeasy's side.
 *
 * Two different things arrive from Claude and they are easy to mistake for
 * one. A sign-in is Claude asking for access as the agent: that is what the
 * setup configures, and it alone says the setup works. A conversation is what
 * Claude's hooks record, and it is listed under the agent only when the hooks
 * signed in as the agent. Hooks that sign in with a key shared by the
 * organization record the conversation without saying whose it is, which
 * leaves the agent's sessions empty with nothing to say why. This says why.
 *
 * Each check counts only what arrived after the step was opened, so nothing an
 * agent did before can confirm a test that has not been run. Once a check is
 * confirmed it stays confirmed while the step is open: what was seen happened,
 * whatever a later read returns.
 *
 * The sign-in list resolves each sign-in against the rules the agent holds
 * now, not the ones it was made under, so a match says that a Claude Tag
 * sign-in fits this agent's rule, not which agent Claude signed in as.
 */
export function ClaudeTagSessionCheck({
  agent,
  signInRule,
  pollMs = POLL_MS,
}: {
  /** The agent being set up. Null until the wizard has made it. */
  agent: SetupAgent | null;
  /**
   * The access rule this wizard saved for Claude, or opened with. Null when
   * it knows of none, and then no sign-in can be told apart from another
   * platform's, so the sign-in is not checked.
   */
  signInRule: SignInRule | null;
  pollMs?: number;
}): JSX.Element {
  const sdk = useSdkClient();
  const organization = useOrganization();
  const browsed = useProject();
  const { can } = useRBAC();
  const [openedAt] = useState(() => new Date());
  // Kept once seen, so a later read that comes back empty changes nothing.
  const [sawSignIn, setSawSignIn] = useState(false);
  const [sawLinked, setSawLinked] = useState(false);
  // Kept once seen: newer conversations push an older one off the page that is
  // read, and what was observed since the step opened stays true.
  const [sawUnlinked, setSawUnlinked] = useState(false);

  // An agent's conversations are in the project it is bound to, which is not
  // always the one being browsed. One bound to no project is watched in the
  // browsed one, and the check names the project so that is not a guess the
  // reader has to make. One bound to a project the reader cannot open cannot
  // be watched at all.
  const bound = agent?.projectId
    ? organization.projects.find((entry) => entry.id === agent.projectId)
    : browsed;
  const watched = bound ?? browsed;
  const projectHidden = bound === undefined;
  const routes = useRoutes({ projectSlug: watched.slug });

  // The decision the conversation list itself makes. Without it the list is
  // narrowed to the viewer's own conversations whatever it is asked for, so
  // "none" from it would mean nothing. No built-in role includes it, so most
  // people setting this up do not hold it. The agent's own conversations can
  // also be read by its editors.
  const canReadAll = !projectHidden && can(authz.chats(watched.id).read());
  const canReadLinked =
    agent !== null && !projectHidden && (canReadAll || agent.canEdit);
  // Reading an agent's sign-ins is its own permission, which an editor of the
  // agent does not necessarily hold.
  const canReadSignIns = agent !== null && agent.canAuthorize;
  const watchesSignIns = canReadSignIns && signInRule !== null && !sawSignIn;

  const signIns = useQuery({
    queryKey: [
      "claude-tag-session-check",
      organization.id,
      agent?.id,
      openedAt.getTime(),
      signInRule?.matchKind,
      signInRule?.subject,
    ],
    queryFn: async ({ signal }) => {
      if (signInRule === null) return false;
      // Sign-ins come newest first, so the ones made since the step opened
      // lead the list. A page that ends on an older one has shown them all;
      // one that does not is followed, up to a limit, in case that many have
      // been made for this agent since.
      let cursor: string | undefined;
      for (let read = 0; read < MAX_SIGN_IN_PAGES; read++) {
        const page = await sdk.agents.listSessions(
          { agentId: agent?.id ?? "", limit: PAGE, cursor },
          undefined,
          { signal },
        );
        const { items, nextCursor } = page.result;
        if (
          items.some((row) => isSignInFromThisSetup(row, signInRule, openedAt))
        ) {
          return true;
        }
        const oldest = items.at(-1);
        if (
          !nextCursor ||
          oldest === undefined ||
          oldest.createdAt < openedAt
        ) {
          return false;
        }
        cursor = nextCursor;
      }
      return false;
    },
    enabled: watchesSignIns,
    refetchInterval: pollMs,
    throwOnError: false,
    retry: false,
  });
  if (!sawSignIn && signIns.data === true) setSawSignIn(true);
  const signedIn = sawSignIn || signIns.data === true;

  const linked = useListChats(
    {
      agentId: agent?.id ?? "",
      source: CLAUDE_TAG,
      from: openedAt,
      limit: 1,
      gramProject: watched.slug,
    },
    undefined,
    {
      enabled: canReadLinked && !sawLinked,
      refetchInterval: pollMs,
      throwOnError: false,
      retry: false,
    },
  );
  const linkedNow = (linked.data?.chats.length ?? 0) > 0;
  if (!sawLinked && linkedNow) setSawLinked(true);
  const hasLinked = sawLinked || linkedNow;

  // Every Claude Tag conversation in the project since the step opened, to see
  // whether any carries no agent. Asked only of someone the list answers in
  // full, and not once the question is settled either way.
  const arriving = useListChats(
    {
      source: CLAUDE_TAG,
      from: openedAt,
      limit: PAGE,
      gramProject: watched.slug,
    },
    undefined,
    {
      enabled: canReadAll && agent !== null && !hasLinked && !sawUnlinked,
      refetchInterval: pollMs,
      throwOnError: false,
      retry: false,
    },
  );
  if (!sawUnlinked && arriving.data?.chats.some((chat) => !chat.agentId)) {
    setSawUnlinked(true);
  }
  // What was seen is about the project, not about this agent: an unlinked
  // conversation may be this reader's test or anyone else's.
  const showUnlinked = canReadAll && sawUnlinked && !hasLinked;

  // Claude got in, nothing is listed under the agent, and whether unlinked
  // conversations are arriving cannot be seen: the viewer may not read them,
  // or the read failed. The likely reason is still worth saying, as a
  // possibility rather than as something observed. Otherwise the second check
  // waits for ever and nothing says why.
  const cannotTell =
    canReadLinked &&
    signedIn &&
    linked.isSuccess &&
    !hasLinked &&
    !showUnlinked &&
    (!canReadAll || arriving.isError);

  const signInStatus: CheckStatus =
    agent === null
      ? "waiting"
      : !canReadSignIns
        ? "no-access"
        : signInRule === null
          ? "not-checked"
          : signedIn
            ? "confirmed"
            : signIns.isError
              ? "failed"
              : signIns.isLoading
                ? "checking"
                : "waiting";

  const linkedStatus: CheckStatus =
    agent === null
      ? "waiting"
      : !canReadLinked
        ? "no-access"
        : hasLinked
          ? "confirmed"
          : linked.isError
            ? "failed"
            : linked.isLoading
              ? "checking"
              : "waiting";

  const checks: { title: string; description: string; status: CheckStatus }[] =
    [
      {
        title: "New Claude Tag sign-in",
        description:
          signInStatus === "no-access"
            ? "Seeing this needs permission to manage this agent's sign-ins."
            : signInStatus === "not-checked"
              ? "Speakeasy can't check this automatically for this agent. To confirm the setup, check in Slack that Claude listed or used tools from this agent's MCP servers."
              : signInStatus === "failed"
                ? "Speakeasy could not read this agent's sign-ins. It will keep trying."
                : signInStatus === "confirmed"
                  ? "A Claude Tag sign-in matched this agent's rule after you opened this step. The setup works."
                  : "Waiting for a Claude Tag sign-in that matches this agent's rule, made after you opened this step. If Claude signed in shortly before, it keeps using that sign-in for up to 15 minutes and does not show here until it signs in again.",
        status: signInStatus,
      },
      {
        title: "Conversation listed under this agent",
        description:
          linkedStatus === "no-access"
            ? projectHidden
              ? "This agent belongs to a project you cannot open, so its conversations cannot be checked from here."
              : `Seeing this needs permission to view agent sessions in the ${watched.name} project, or to edit this agent.`
            : linkedStatus === "failed"
              ? "Speakeasy could not read this agent's conversations. It will keep trying."
              : linkedStatus === "confirmed"
                ? `A Claude Tag conversation active since you opened this step is listed under this agent in the ${watched.name} project.`
                : `Looking for a Claude Tag conversation, active since you opened this step, listed under this agent in the ${watched.name} project.`,
        status: linkedStatus,
      },
    ];

  return (
    <div className="space-y-3">
      <ol className="divide-border border-border divide-y border">
        {checks.map((check, index) => {
          const status = STATUS[check.status];
          return (
            <li
              key={check.title}
              className="flex items-start justify-between gap-6 px-4 py-3"
            >
              <div className="flex min-w-0 items-baseline gap-3">
                <span className="text-muted-foreground font-mono text-xs">
                  {String(index + 1).padStart(2, "0")}
                </span>
                <div className="min-w-0">
                  <Text className="font-medium">{check.title}</Text>
                  <Text muted small>
                    {check.description}
                  </Text>
                </div>
              </div>
              {/* A fixed width, so a status changing its word moves nothing
                  beside it. */}
              <span
                role="status"
                aria-label={`${check.title}: ${status.label}`}
                className="flex h-5 w-32 shrink-0 items-center justify-end gap-2"
              >
                <span
                  aria-hidden="true"
                  className={cn("size-2 rounded-full", status.dot)}
                />
                <span
                  className={cn(
                    "font-mono text-[10px] tracking-[0.08em] whitespace-nowrap uppercase",
                    status.text,
                  )}
                >
                  {status.label}
                </span>
              </span>
            </li>
          );
        })}
      </ol>

      {showUnlinked && (
        <Alert
          variant="warning"
          title="Some Claude Tag conversations are not linked to an agent"
        >
          <p>
            Since you opened this step, Claude Tag conversations have reached
            the {watched.name} project without being linked to any agent. They
            may be from your test or from someone else&apos;s, so this does not
            say whether your test arrived.
          </p>
          <p className="mt-2">
            This happens when Claude&apos;s hooks sign in with a key shared by
            your whole organization: Speakeasy records the conversation but
            cannot tell which agent it belongs to. Linking conversations to an
            agent needs hooks that sign in as the agent, which is not available
            yet. You can read these conversations in{" "}
            <Link
              to={routes.agentSessions.href()}
              className="underline underline-offset-4 hover:no-underline"
            >
              Agent Sessions
            </Link>
            {watched.id === browsed.id
              ? ""
              : ` for the ${watched.name} project`}
            .
          </p>
        </Alert>
      )}

      {cannotTell && (
        <Alert variant="info" title="Why no conversation may be listed yet">
          <p>
            A Claude Tag sign-in matched this agent&apos;s rule. If
            Claude&apos;s hooks are installed, its conversations are recorded
            too, but they are not listed under this agent: the hooks sign in
            with a key shared by your whole organization, so Speakeasy cannot
            tell which agent a conversation belongs to.
          </p>
          <p className="mt-2">
            Linking them needs hooks that sign in as the agent, which is not
            available yet.
          </p>
        </Alert>
      )}
    </div>
  );
}
