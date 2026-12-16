import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/Dropdown";
import { useProject } from "@/contexts/Auth";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { Check, ChevronDown } from "lucide-react";
import { useState } from "react";
import { RestoreSkillVersionDialog } from "./RestoreSkillVersionDialog";
import { versionLabel } from "./version-label";
import {
  versionChangeDirection,
  type VersionChangeDirection,
} from "./version-selection";

/**
 * Picks which version of a skill the file viewer shows. Each entry names the
 * version by hash, created date and file count; any version other than the
 * current one can be made current from here.
 */
export function SkillVersionPicker({
  skillId,
  versions,
  currentVersion,
  viewedVersion,
  onSelect,
  hasMore,
  loadingMore,
  onLoadMore,
}: {
  skillId: string;
  /** Loaded versions, newest first. */
  versions: readonly SkillVersion[];
  currentVersion: SkillVersion;
  viewedVersion: SkillVersion;
  onSelect: (version: SkillVersion) => void;
  hasMore: boolean;
  loadingMore: boolean;
  onLoadMore: () => void;
}): JSX.Element {
  const project = useProject();
  const [open, setOpen] = useState(false);
  const [restoreTarget, setRestoreTarget] = useState<{
    version: SkillVersion;
    direction: VersionChangeDirection;
  } | null>(null);
  // The current version is always offered, even before the list loads.
  const rows = versions.some((version) => version.id === currentVersion.id)
    ? versions
    : [currentVersion, ...versions];

  return (
    <>
      <DropdownMenu open={open} onOpenChange={setOpen}>
        <DropdownMenuTrigger asChild>
          <button
            type="button"
            aria-label="Skill version"
            className="hover:bg-muted focus-visible:ring-ring flex items-center gap-2 px-2 py-1 text-sm focus-visible:ring-2 focus-visible:outline-none"
          >
            <span>{versionLabel(viewedVersion)}</span>
            <ChevronDown className="text-muted-foreground size-4" />
          </button>
        </DropdownMenuTrigger>
        {/* The page cannot scroll while the menu is open, so the menu must
            fit the space below the trigger and scroll its own rows. */}
        <DropdownMenuContent
          align="start"
          className="max-h-[min(24rem,var(--radix-dropdown-menu-content-available-height))] w-[26rem] overflow-y-auto p-1"
        >
          {rows.map((version) => {
            const direction = versionChangeDirection(version, currentVersion);
            return (
              <DropdownMenuItem
                key={version.id}
                className="flex items-center gap-3"
                onSelect={() => onSelect(version)}
              >
                <span className="min-w-0 flex-1 truncate">
                  {versionLabel(version)}
                </span>
                {version.id === viewedVersion.id && (
                  <Check className="size-4 shrink-0" aria-label="Shown" />
                )}
                {direction && version.specValid && (
                  <RequireScope
                    scope="skill:write"
                    resourceId={project.id}
                    level="component"
                    reason="You need write access to change the current skill version."
                  >
                    <Button
                      size="xs"
                      variant="secondary"
                      onClick={(event) => {
                        // Rolling back is its own action, not a selection.
                        event.stopPropagation();
                        event.preventDefault();
                        setOpen(false);
                        setRestoreTarget({ version, direction });
                      }}
                    >
                      {direction === "backward" ? "Roll back" : "Promote"}
                    </Button>
                  </RequireScope>
                )}
              </DropdownMenuItem>
            );
          })}
          {hasMore && (
            <DropdownMenuItem
              disabled={loadingMore}
              onSelect={(event) => {
                event.preventDefault();
                onLoadMore();
              }}
            >
              <span className="text-muted-foreground">
                {loadingMore ? "Loading..." : "Load older versions"}
              </span>
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      <RestoreSkillVersionDialog
        skillId={skillId}
        version={restoreTarget?.version ?? null}
        direction={restoreTarget?.direction ?? null}
        currentVersion={currentVersion}
        onClose={() => setRestoreTarget(null)}
      />
    </>
  );
}
