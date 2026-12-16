import { Checkbox } from "@/components/ui/Checkbox";
import { Skeleton } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import type { SkillEditSuggestionChange } from "@gram/client/models/components/skilleditsuggestionchange.js";
import { lazy, Suspense } from "react";
import { languageForPath } from "./skill-files";
import {
  SkillSuggestionComment,
  SkillSuggestionMarker,
  type SkillSuggestionActions,
} from "./SkillSuggestionComment";
import type { SuggestedFileGroup } from "./suggestion-changes";

const SkillPatchDiff = lazy(() =>
  import("./SkillTextDiff").then((module) => ({
    default: module.SkillPatchDiff,
  })),
);

/**
 * Proposed changes to supporting files, one block per file. Each change shows
 * its own patch, since the files themselves are not loaded for review.
 */
export function SuggestedFileChanges({
  groups,
  selection,
  review,
}: {
  groups: SuggestedFileGroup[];
  /** Present when the reviewer can pick changes to apply together. */
  selection?: {
    selected: ReadonlySet<string>;
    onToggle: (changeId: string) => void;
    disabled: boolean;
  };
  /** Present where a change's rationale and Apply action can be opened. */
  review?: {
    open: ReadonlySet<string>;
    onToggleOpen: (changeId: string) => void;
    actionsFor: (change: SkillEditSuggestionChange) => SkillSuggestionActions;
  };
}): JSX.Element | null {
  if (groups.length === 0) return null;

  return (
    <div className="space-y-6">
      {groups.map((group) => (
        <section key={group.path} aria-label={group.path} className="space-y-2">
          <div className="flex items-baseline justify-between gap-3">
            <Text className="truncate font-mono text-sm" title={group.path}>
              {group.path}
            </Text>
            <Text small muted className="shrink-0">
              {group.changes.length === 1
                ? "1 change"
                : `${group.changes.length} changes`}
            </Text>
          </div>
          {group.changes.map((change, index) => (
            <div key={change.id} className="space-y-1">
              {(selection || review) && (
                <div className="flex items-center gap-2">
                  {selection && (
                    <Checkbox
                      checked={selection.selected.has(change.id)}
                      onCheckedChange={() => selection.onToggle(change.id)}
                      disabled={selection.disabled}
                      aria-label={`Select change ${index + 1} to ${group.path} to apply as a batch`}
                    />
                  )}
                  {review && (
                    <SkillSuggestionMarker
                      open={review.open.has(change.id)}
                      onToggle={() => review.onToggleOpen(change.id)}
                    />
                  )}
                </div>
              )}
              {review?.open.has(change.id) && (
                <SkillSuggestionComment
                  change={change}
                  actions={review.actionsFor(change)}
                />
              )}
              <Suspense fallback={<Skeleton className="h-32 w-full" />}>
                <SkillPatchDiff
                  patch={change.proposedDiff}
                  lang={languageForPath(group.path)}
                />
              </Suspense>
            </div>
          ))}
        </section>
      ))}
    </div>
  );
}
