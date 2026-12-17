import { InlineEmptyState } from "@/components/inline-empty-state";
import { RequireScope } from "@/components/require-scope";
import { ErrorAlert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Heading } from "@/components/ui/Heading";
import { SkeletonParagraph } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import { useSession } from "@/contexts/Auth";
import type { SkillChangeRequest } from "@gram/client/models/components/skillchangerequest.js";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { useCloseSkillChangeRequestMutation } from "@gram/client/react-query/closeSkillChangeRequest.js";
import { useMembers } from "@gram/client/react-query/members.js";
import { useMergeSkillChangeRequestMutation } from "@gram/client/react-query/mergeSkillChangeRequest.js";
import { useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { ChangeStatusBadge, StaleBadge } from "./change-status-badges";
import { invalidateSkillQueries } from "./invalidate-skill-queries";
import { SkillManifestDialog } from "./SkillManifestDialog";
import { proposalSide, versionSide } from "./skill-diff-sides";
import { SkillChangeReview, SkillProposalReview } from "./SkillVersionDiff";

const PROPOSED = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
});

type Action = "merge" | "close";

/**
 * One change request, laid out for review: its title, status and the files
 * it changes. An open one compares with the skill's current version and
 * carries the actions that merge, edit or close it. A merged or closed one is
 * read-only, and compares with the version it was based on.
 */
export function SkillChangeRequestPanel({
  skillId,
  changeRequest,
  current,
  base,
  mergedVersion,
  versionsLoaded = true,
  onResolved,
}: {
  skillId: string;
  changeRequest: SkillChangeRequest;
  /** The skill's current version, which a merge would replace. */
  current: SkillVersion;
  /** The version the change was based on, for one that is no longer open. */
  base?: SkillVersion;
  /** The version a merge recorded. */
  mergedVersion?: SkillVersion;
  /** False while `base` and `mergedVersion` are still being read. */
  versionsLoaded?: boolean;
  /** Called once the change request is merged or closed. */
  onResolved?: () => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const merge = useMergeSkillChangeRequestMutation();
  const close = useCloseSkillChangeRequestMutation();
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState<Action | null>(null);
  const [editOpen, setEditOpen] = useState(false);
  const busy = submitting !== null;
  const isOpen = changeRequest.status === "open";

  const submit = async (action: Action): Promise<void> => {
    setError(null);
    setSubmitting(action);
    const target = { id: skillId, changeRequestId: changeRequest.id };
    try {
      if (action === "merge") {
        // Merge the revision on screen. A newer one is refused, so nobody
        // merges a draft they have not seen.
        await merge.mutateAsync({
          request: {
            mergeSkillChangeRequestRequestBody: {
              ...target,
              revision: changeRequest.revision,
            },
          },
        });
        toast.success("Change merged");
      } else {
        await close.mutateAsync({
          request: { resolveSkillChangeRequestRequestBody: target },
        });
        toast.success("Change closed");
      }
      await invalidateSkillQueries(queryClient).catch(() => undefined);
      setSubmitting(null);
      onResolved?.();
      return;
    } catch (submitError) {
      setError(
        submitError instanceof Error
          ? submitError.message
          : "Unable to update the change.",
      );
    }
    // A refused merge or close can mean the change moved on; reload it.
    await invalidateSkillQueries(queryClient).catch(() => undefined);
    setSubmitting(null);
  };

  return (
    <div className="space-y-6">
      <div className="space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0 space-y-1.5">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
              <Heading variant="h4" className="normal-case">
                {changeRequest.title}
              </Heading>
              <div className="flex items-center gap-2">
                {changeRequest.outOfDate && <StaleBadge />}
                <ChangeStatusBadge status={changeRequest.status} />
              </div>
            </div>
            <Text muted small className="block">
              <ProposedBy
                userId={changeRequest.createdByUserId}
                createdAt={changeRequest.createdAt}
              />
              {!isOpen && (
                <>
                  {" · "}
                  <ResolvedBy
                    status={changeRequest.status}
                    userId={changeRequest.resolvedByUserId}
                    resolvedAt={changeRequest.resolvedAt}
                  />
                </>
              )}
            </Text>
            {changeRequest.description && (
              <Text small className="block max-w-3xl whitespace-pre-wrap">
                {changeRequest.description}
              </Text>
            )}
          </div>
          {isOpen && (
            <RequireScope
              scope="skill:write"
              level="component"
              reason="You need permission to edit skills."
            >
              <div className="flex shrink-0 gap-2">
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={busy}
                  onClick={() => setEditOpen(true)}
                >
                  Edit
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={busy}
                  onClick={() => void submit("close")}
                >
                  {submitting === "close" ? "Closing..." : "Close"}
                </Button>
                <Button
                  size="sm"
                  disabled={busy || changeRequest.outOfDate}
                  title={
                    changeRequest.outOfDate
                      ? "Edit the change to bring it up to date first."
                      : "Records this as the skill's new version, which agents then get."
                  }
                  onClick={() => void submit("merge")}
                >
                  {submitting === "merge" ? "Merging..." : "Merge"}
                </Button>
              </div>
            </RequireScope>
          )}
        </div>
        {error && <ErrorAlert title="Change not updated" error={error} />}
      </div>
      {isOpen ? (
        <SkillProposalReview
          // The review keeps which files are open, so start it afresh when
          // either side becomes a different tree.
          key={`${current.id}:${changeRequest.updatedAt.getTime()}`}
          skillId={skillId}
          base={current}
          proposal={changeRequest}
        />
      ) : (
        <ResolvedChangeReview
          skillId={skillId}
          changeRequest={changeRequest}
          current={current}
          base={base}
          mergedVersion={mergedVersion}
          versionsLoaded={versionsLoaded}
        />
      )}
      {isOpen && (
        <SkillManifestDialog
          key={editOpen ? "edit" : "closed"}
          mode="edit-proposal"
          open={editOpen}
          onOpenChange={setEditOpen}
          skillId={skillId}
          changeRequest={changeRequest}
          // Saving marks the draft as written against the version on screen.
          derivedFromVersionId={current.id}
          initialContent={changeRequest.content}
          existingFiles={changeRequest.files}
        />
      )}
    </div>
  );
}

/**
 * What a merged or closed change request changed, against the version it was
 * based on. A merged one keeps no files of its own, so its newer side is the
 * version the merge recorded.
 */
function ResolvedChangeReview({
  skillId,
  changeRequest,
  current,
  base,
  mergedVersion,
  versionsLoaded,
}: {
  skillId: string;
  changeRequest: SkillChangeRequest;
  current: SkillVersion;
  base: SkillVersion | undefined;
  mergedVersion: SkillVersion | undefined;
  versionsLoaded: boolean;
}): JSX.Element {
  const merged = changeRequest.status === "merged";
  const older = useMemo(() => (base ? versionSide(base) : undefined), [base]);
  const mergedSide = useMemo(
    () => (mergedVersion ? versionSide(mergedVersion) : undefined),
    [mergedVersion],
  );
  const proposed = useMemo(
    () =>
      proposalSide({
        id: changeRequest.id,
        content: changeRequest.content,
        files: changeRequest.files,
      }),
    [changeRequest.id, changeRequest.content, changeRequest.files],
  );
  const currentSide = useMemo(() => versionSide(current), [current]);

  if (!versionsLoaded) return <SkeletonParagraph lines={6} />;
  if (merged) {
    if (!older || !mergedSide) {
      return (
        <InlineEmptyState
          icon="file-diff"
          heading="The files of this change could not be loaded"
          description="The versions it was merged between are not available."
        />
      );
    }
    return (
      <SkillChangeReview
        skillId={skillId}
        older={older}
        newer={mergedSide}
        emptyHeading="This merge changed no files"
      />
    );
  }
  // The version it was based on is the fair comparison. Should that one be
  // unreadable, the current version stands in, and the header names it.
  return (
    <SkillChangeReview
      skillId={skillId}
      older={older ?? currentSide}
      newer={proposed}
      emptyHeading="This change proposed nothing new"
      emptyDescription="It matches the version it is compared with."
    />
  );
}

/** How a change's proposer or resolver is named: by name, or as "you". */
function usePersonName(userId: string | undefined): string {
  const { user } = useSession();
  const isViewer = userId === user.id;
  const membersQuery = useMembers(undefined, undefined, {
    throwOnError: false,
    enabled: !!userId && !isViewer,
  });
  if (isViewer) return "you";
  const member = membersQuery.data?.members.find((m) => m.id === userId);
  return member?.name || member?.email || "a team member";
}

/** Names the person who proposed a change, and when. */
function ProposedBy({
  userId,
  createdAt,
}: {
  userId: string;
  createdAt: Date;
}): JSX.Element {
  const who = usePersonName(userId);
  return (
    <>
      Proposed by {who} on {PROPOSED.format(createdAt)}
    </>
  );
}

/** Names the person who merged or closed a change, and when. */
function ResolvedBy({
  status,
  userId,
  resolvedAt,
}: {
  status: string;
  userId: string | undefined;
  resolvedAt: Date | undefined;
}): JSX.Element {
  const who = usePersonName(userId);
  const verb = status === "merged" ? "Merged" : "Closed";
  return (
    <>
      {verb}
      {userId ? ` by ${who}` : ""}
      {resolvedAt ? ` on ${PROPOSED.format(resolvedAt)}` : ""}
    </>
  );
}
