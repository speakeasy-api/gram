import { InlineEmptyState } from "@/components/inline-empty-state";
import { ErrorAlert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { SkeletonParagraph } from "@/components/ui/Skeleton";
import { useRoutes } from "@/routes";
import { ArrowLeft } from "lucide-react";
import { Link, useNavigate, useParams } from "react-router";
import { SkillChangeRequestPanel } from "./SkillChangeRequests";
import { useSkillDetailContext } from "./SkillDetailContext";
import { SuggestedSkillEditSection } from "./SuggestedSkillEditSection";
import {
  SUGGESTION_CHANGE_ID,
  useSkillChangeRequest,
  useSkillVersionsById,
} from "./use-skill-change-requests";
import { useSkillSuggestionReview } from "./use-skill-suggestion";

/**
 * One change to a skill, with what it changes. The id in the URL names a
 * change request, in any status, or the suggested edit. An open change
 * request carries the actions that decide it; a merged or closed one is
 * read-only.
 */
export default function SkillChangeDetail(): JSX.Element {
  const { skillQueryData } = useSkillDetailContext();
  const { changeRequestId: changeId } = useParams<{
    changeRequestId?: string;
  }>();
  const { skill, latestVersion } = skillQueryData;
  const routes = useRoutes();
  const navigate = useNavigate();
  const listHref = routes.skills.detail.changes.href(skill.id);
  const isSuggestion = changeId === SUGGESTION_CHANGE_ID;
  const lookup = useSkillChangeRequest(
    skill.id,
    isSuggestion ? undefined : changeId,
  );
  const suggestionReview = useSkillSuggestionReview(skill.id);
  const { changeRequest } = lookup;

  // A change that is no longer open is shown against the version it was
  // based on, and a merged one as the version the merge recorded.
  const resolved = !!changeRequest && changeRequest.status !== "open";
  const versionLookup = useSkillVersionsById(
    skill.id,
    resolved
      ? [changeRequest.baseVersionId, changeRequest.mergedVersionId]
      : [],
  );

  let body: JSX.Element;
  if (isSuggestion) {
    if (suggestionReview.suggestion && latestVersion) {
      body = (
        <SuggestedSkillEditSection
          skillId={skill.id}
          latestVersion={latestVersion}
        />
      );
    } else if (suggestionReview.isPending) {
      body = <SkeletonParagraph lines={4} />;
    } else if (suggestionReview.loadError) {
      // A failed lookup says nothing about whether the suggestion is open.
      body = (
        <div className="flex flex-col items-start gap-3">
          <ErrorAlert
            title="Unable to load the suggested edit"
            error={suggestionReview.loadError}
          />
          <Button
            size="sm"
            variant="secondary"
            onClick={() => suggestionReview.retry()}
          >
            Retry
          </Button>
        </div>
      );
    } else {
      body = (
        <InlineEmptyState
          icon="git-pull-request"
          heading="This suggested edit is no longer open"
          description="It was approved or dismissed. Go back to the list to see what is still open."
        />
      );
    }
  } else if (lookup.error) {
    body = (
      <ErrorAlert title="Unable to load this change" error={lookup.error} />
    );
  } else if (changeRequest && latestVersion) {
    body = (
      <SkillChangeRequestPanel
        skillId={skill.id}
        changeRequest={changeRequest}
        current={latestVersion}
        base={versionLookup.versions.get(changeRequest.baseVersionId)}
        mergedVersion={
          changeRequest.mergedVersionId
            ? versionLookup.versions.get(changeRequest.mergedVersionId)
            : undefined
        }
        versionsLoaded={versionLookup.loaded}
        onResolved={() => void navigate(listHref)}
      />
    );
  } else if (!lookup.loaded) {
    body = <SkeletonParagraph lines={4} />;
  } else {
    body = (
      <InlineEmptyState
        icon="git-pull-request"
        heading="This change request could not be found"
        description="Go back to the list to see the skill's change requests."
      />
    );
  }

  return (
    <>
      <Link
        to={listHref}
        className="text-muted-foreground hover:text-foreground inline-flex items-center gap-1 text-sm"
      >
        <ArrowLeft className="size-4" aria-hidden />
        All change requests
      </Link>
      {body}
    </>
  );
}
