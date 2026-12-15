import { useRoutes } from "@/routes";
import { Link } from "react-router";
import { RequirePluginWrite } from "@/components/require-plugin-write";
import { usePluginWriteAccess } from "@/hooks/usePluginWriteAccess";
import {
  StatusBanner,
  type StatusBannerTone,
} from "@/components/status-banner";
import { Checkbox } from "@/components/ui/Checkbox";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/Popover";
import { Spinner } from "@/components/ui/Spinner";
import { Text } from "@/components/ui/Text";
import { useDrainInfiniteQuery } from "@/hooks/useDrainInfiniteQuery";
import type { DistributionPlugin } from "@gram/client/models/components/distributionplugin.js";
import type { Skill } from "@gram/client/models/components/skill.js";
import { useDistributeSkillMutation } from "@gram/client/react-query/distributeSkill.js";
import { useDistributionPlugins } from "@gram/client/react-query/distributionPlugins.js";
import {
  invalidateAllSkillDistributions,
  useSkillDistributionsInfinite,
} from "@gram/client/react-query/skillDistributions.js";
import { useUndistributeSkillMutation } from "@gram/client/react-query/undistributeSkill.js";
import { Button } from "@/components/ui/Button";
import { cn } from "@/lib/utils";
import { useQueryClient } from "@tanstack/react-query";
import {
  AlertTriangle,
  ChevronDown,
  CircleAlert,
  CircleCheck,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { toast } from "sonner";

function summarizePluginSelection(
  selectedIds: string[],
  plugins: DistributionPlugin[],
): string {
  if (selectedIds.length === 0) return "No plugins selected";
  const firstName =
    plugins.find((plugin) => plugin.id === selectedIds[0])?.name ??
    selectedIds[0];
  if (selectedIds.length === 1) return firstName ?? "1 plugin";
  return `${firstName} & ${selectedIds.length - 1} more`;
}

function describeSaveResult(addedCount: number, removedCount: number): string {
  if (addedCount > 0 && removedCount > 0) {
    return "Updated plugin distributions";
  }
  if (removedCount > 0) {
    return removedCount > 1
      ? `Removed from ${removedCount} plugins`
      : "Removed from plugin";
  }
  return addedCount > 1
    ? `Distributed to ${addedCount} plugins`
    : "Distributed to plugin";
}

function saveButtonLabel(isSaving: boolean, isDistributed: boolean): string {
  if (isSaving) return "Saving";
  if (isDistributed) return "Update";
  return "Distribute";
}

/**
 * The distribution status banner at the top of the skill detail page:
 * summarizes which plugins carry this skill and lets writers stage and save
 * plugin membership changes in one place. When the skill has nothing the
 * distribute endpoint would accept (no versions, or none valid), the banner
 * turns red and explains what blocks distribution instead of offering the
 * picker.
 */
export function SkillPluginBanner({
  skill,
}: {
  skill: Skill;
}): JSX.Element | null {
  const skillId = skill.id;
  const routes = useRoutes();
  const queryClient = useQueryClient();
  const canWritePlugin = usePluginWriteAccess();
  const { data: pluginsData } = useDistributionPlugins({ skillId }, undefined, {
    throwOnError: false,
  });
  const distributionsQuery = useSkillDistributionsInfinite(
    { skillId, limit: 50 },
    undefined,
    { throwOnError: false },
  );
  // The picker seeds and diffs against the complete membership; a partial
  // page would show later-page memberships as unchecked and no-op re-saves.
  useDrainInfiniteQuery(distributionsQuery);
  const isMembershipLoaded =
    !!distributionsQuery.data && !distributionsQuery.hasNextPage;
  const distributions = useMemo(
    () =>
      distributionsQuery.data?.pages.flatMap(
        (page) => page.result.distributions,
      ) ?? [],
    [distributionsQuery.data?.pages],
  );

  const distribute = useDistributeSkillMutation();
  const undistribute = useUndistributeSkillMutation();
  const [selectedPluginIds, setSelectedPluginIds] = useState<string[]>([]);
  const [isPickerOpen, setIsPickerOpen] = useState(false);
  // Shared mutation observers only reflect their latest call, so a local flag
  // covers the whole allSettled batch to keep the controls locked until it ends.
  const [isSaving, setIsSaving] = useState(false);

  // Sort+join so the effect only re-fires when membership actually changes,
  // not on every unrelated refetch.
  const memberKey = distributions
    .map((distribution) => distribution.pluginId)
    .sort()
    .join(",");

  // Seed the picker's staged selection from committed membership on load and
  // whenever it changes underneath us (e.g. after a successful save). Not
  // tied to isPickerOpen — closing the popover must not discard an
  // in-progress, unsaved selection.
  useEffect(() => {
    setSelectedPluginIds(memberKey ? memberKey.split(",") : []);
  }, [memberKey]);

  // Don't flash the "not distributed" warning while either side still loads,
  // and don't derive picker state from a partially drained membership.
  if (!pluginsData || (!isMembershipLoaded && !distributionsQuery.error)) {
    return null;
  }

  const plugins = pluginsData.plugins;
  const isDistributed = distributions.length > 0;
  const memberIdSet = new Set(
    distributions.map((distribution) => distribution.pluginId),
  );
  const selectedIdSet = new Set(selectedPluginIds);
  const hasChanges =
    selectedPluginIds.some((id) => !memberIdSet.has(id)) ||
    distributions.some(
      (distribution) => !selectedIdSet.has(distribution.pluginId),
    );
  const togglePlugin = (pluginId: string) => {
    setSelectedPluginIds((prev) =>
      prev.includes(pluginId)
        ? prev.filter((id) => id !== pluginId)
        : [...prev, pluginId],
    );
  };

  const handleSave = async () => {
    if (!canWritePlugin) return;
    const toAdd = selectedPluginIds.filter((id) => !memberIdSet.has(id));
    const toRemove = distributions.filter(
      (distribution) => !selectedIdSet.has(distribution.pluginId),
    );
    if ((toAdd.length === 0 && toRemove.length === 0) || isSaving) return;
    setIsSaving(true);
    try {
      // allSettled + unconditional invalidation: some mutations in the batch
      // may succeed even when others fail, and the cache must reflect what the
      // server actually committed.
      const results = await Promise.allSettled([
        ...toAdd.map((pluginId) =>
          distribute.mutateAsync({
            request: {
              distributeSkillRequestBody: { id: skillId, pluginId },
            },
          }),
        ),
        ...toRemove.map((distribution) =>
          undistribute.mutateAsync({
            request: {
              undistributeSkillRequestBody: {
                id: skillId,
                pluginId: distribution.pluginId,
              },
            },
          }),
        ),
      ]);
      await invalidateAllSkillDistributions(queryClient);
      const firstFailure = results.find(
        (result) => result.status === "rejected",
      );
      if (firstFailure) {
        toast.error(
          firstFailure.reason instanceof Error
            ? firstFailure.reason.message
            : "Failed to update plugin distributions",
        );
        return;
      }
      toast.success(describeSaveResult(toAdd.length, toRemove.length));
    } finally {
      setIsSaving(false);
    }
  };

  const isBlocked = !skill.hasValidVersion;
  const blockedReason =
    skill.versionCount === 0
      ? "This skill has no recorded versions yet. Record a SKILL.md manifest before it can be distributed."
      : "This skill has no version it can distribute. Fix the validation errors in SKILL.md and record a new version. Once a skill has an authored version, its captured versions are not distributed.";

  const isRefetching = distributionsQuery.isFetching && isMembershipLoaded;

  let tone: StatusBannerTone;
  let headline: JSX.Element;
  if (isBlocked) {
    tone = "destructive";
    headline = (
      <>
        <CircleAlert className="text-destructive h-4 w-4 shrink-0" />
        <Text className="text-destructive text-base font-semibold">
          Distribution blocked
        </Text>
      </>
    );
  } else if (isDistributed) {
    tone = "success";
    headline = (
      <>
        <CircleCheck className="text-emerald-500 h-4 w-4 shrink-0" />
        <Text className="text-emerald-500 text-base font-semibold">
          Distributed to {distributions.length} plugin
          {distributions.length > 1 ? "s" : ""}
        </Text>
      </>
    );
  } else {
    tone = "warning";
    headline = (
      <>
        <AlertTriangle className="text-warning-foreground h-4 w-4 shrink-0" />
        <Text className="text-warning-foreground text-base font-semibold">
          Not distributed to any plugin
        </Text>
      </>
    );
  }

  return (
    <StatusBanner tone={tone}>
      <div className="flex items-center justify-between gap-8 p-6">
        <div className="flex max-w-md flex-col gap-3">
          <div className="flex items-center gap-2">
            {headline}
            {isRefetching && (
              <Spinner className="text-muted-foreground ml-1 h-3.5 w-3.5" />
            )}
          </div>
          <Text variant="small" className="text-muted-foreground/90">
            {isBlocked
              ? blockedReason
              : "Plugins are the preferred way to distribute skills to your organization's users. Skills distributed to a plugin ship inside the plugin package and reach everyone who installs it."}
          </Text>
          {isDistributed && (
            <div className="flex flex-wrap gap-x-3 gap-y-1">
              {distributions.map((distribution) => (
                <Link
                  key={distribution.pluginId}
                  to={`${routes.plugins.detail.href(distribution.pluginId)}?skillId=${encodeURIComponent(skillId)}`}
                  className="text-sm underline underline-offset-4"
                >
                  View {distribution.pluginName}
                </Link>
              ))}
            </div>
          )}
          {!isBlocked && plugins.length > 0 && (
            <RequirePluginWrite>
              <div className="flex items-center gap-2">
                <Popover open={isPickerOpen} onOpenChange={setIsPickerOpen}>
                  <PopoverTrigger asChild>
                    <button
                      type="button"
                      className="border-input bg-background hover:bg-muted flex h-8 w-56 items-center justify-between gap-2 border px-3 text-sm shadow-xs outline-none"
                    >
                      <span
                        className={cn(
                          "truncate",
                          selectedPluginIds.length === 0 &&
                            "text-muted-foreground",
                        )}
                      >
                        {summarizePluginSelection(selectedPluginIds, plugins)}
                      </span>
                      <ChevronDown className="text-muted-foreground size-4 shrink-0" />
                    </button>
                  </PopoverTrigger>
                  <PopoverContent align="start" className="w-80 p-1">
                    <div className="flex max-h-56 flex-col gap-0.5 overflow-y-auto">
                      {plugins.map((plugin) => (
                        <label
                          key={plugin.id}
                          className="hover:bg-accent flex cursor-pointer items-start gap-2 px-2 py-1.5 text-sm"
                        >
                          {/* Disabled while saving: the post-save reseed
                              would silently discard mid-flight toggles. */}
                          <Checkbox
                            checked={selectedPluginIds.includes(plugin.id)}
                            disabled={isSaving}
                            onCheckedChange={() => togglePlugin(plugin.id)}
                            className="mt-0.5"
                          />
                          <div className="flex flex-col">
                            <span>{plugin.name}</span>
                            {plugin.description && (
                              <span className="text-muted-foreground text-xs">
                                {plugin.description}
                              </span>
                            )}
                          </div>
                        </label>
                      ))}
                    </div>
                  </PopoverContent>
                </Popover>
                <Button
                  size="sm"
                  disabled={!hasChanges || isSaving}
                  onClick={() => void handleSave()}
                >
                  {isSaving && (
                    <Button.LeftIcon>
                      <Spinner />
                    </Button.LeftIcon>
                  )}
                  <Button.Text>
                    {saveButtonLabel(isSaving, isDistributed)}
                  </Button.Text>
                </Button>
              </div>
            </RequirePluginWrite>
          )}
        </div>
        <ClientIconFan />
      </div>
    </StatusBanner>
  );
}

// A little fanned stack of client badges — purely decorative, gestures at
// "this is what publishing unlocks" without claiming these are the only
// supported clients.
function ClientIconFan(): React.JSX.Element {
  return (
    <div className="relative hidden h-36 shrink-0 sm:block" aria-hidden="true">
      <div className="absolute inset-6 rounded-full bg-black/15 blur-2xl" />
      <img
        src="/icons/decorative/plugin-clients.webp"
        alt=""
        className="relative h-full w-full mr-10 object-contain drop-shadow-xl"
      />
    </div>
  );
}
