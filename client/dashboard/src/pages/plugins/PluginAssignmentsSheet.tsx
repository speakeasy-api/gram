import { MemberFacepile } from "@/components/member-facepile";
import { MultiSelect } from "@/components/ui/MultiSelect";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Text } from "@/components/ui/Text";
import type { PluginAssignment } from "@gram/client/models/components/pluginassignment.js";
import { useSetPluginAssignmentsMutation } from "@gram/client/react-query/setPluginAssignments";
import { Button } from "@/components/ui/Button";
import { useMemo, useState } from "react";
import { useAudienceOptions } from "./use-audience-options";
import { Users } from "lucide-react";
import { toast } from "sonner";
import { InstallModeList } from "./InstallModeList";
import {
  DEFAULT_INSTALL_MODE,
  toSavedInstallMode,
  type InstallMode,
} from "./install-modes";
import {
  individualMemberFacepileForUrns,
  isIndividualMemberPrincipal,
} from "./principals";

const COLLAPSE_MEMBER_ASSIGNMENTS_AT = 5;

function MemberAssignmentSummary({
  members,
}: {
  members: ReturnType<typeof individualMemberFacepileForUrns>;
}): JSX.Element {
  return (
    <MemberFacepile
      members={members}
      renderTrigger={({ label, onClick, onKeyDown }) => (
        <span
          role="button"
          tabIndex={0}
          aria-label={`Show ${label}`}
          onClick={onClick}
          onKeyDown={onKeyDown}
          className="bg-muted hover:bg-accent flex h-6 shrink-0 items-center gap-1.5 px-2 font-sans text-xs normal-case tracking-normal transition-colors"
        >
          <Users
            className="text-muted-foreground size-3.5"
            aria-hidden="true"
          />
          {label}
        </span>
      )}
    />
  );
}

export function PluginAssignmentsSheet({
  pluginId,
  pluginName,
  assignments,
  open,
  onOpenChange,
  onSaved,
}: {
  pluginId: string;
  pluginName: string;
  assignments: PluginAssignment[];
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSaved: () => void;
}): JSX.Element {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        side="right"
        className="flex w-full flex-col gap-0 sm:max-w-md"
      >
        <SheetHeader className="px-6 pt-6">
          <SheetTitle>Manage assignments</SheetTitle>
          <SheetDescription>
            Choose who receives <strong>{pluginName}</strong>. Assignments apply
            on each device's next sync.
          </SheetDescription>
        </SheetHeader>
        {/* Remount the editor on each open so its draft always re-seeds from the
            plugin's current assignments. */}
        {open && (
          <AssignmentsEditor
            pluginId={pluginId}
            assignments={assignments}
            onOpenChange={onOpenChange}
            onSaved={onSaved}
          />
        )}
      </SheetContent>
    </Sheet>
  );
}

function AssignmentsEditor({
  pluginId,
  assignments,
  onOpenChange,
  onSaved,
}: {
  pluginId: string;
  assignments: PluginAssignment[];
  onOpenChange: (open: boolean) => void;
  onSaved: () => void;
}): JSX.Element {
  // Seed the draft from the stored assignments.
  const initialUrns = useMemo(
    () => assignments.map((a) => a.principalUrn),
    [assignments],
  );
  const [selected, setSelected] = useState<string[]>(initialUrns);
  const [modeByUrn, setModeByUrn] = useState<Record<string, InstallMode>>(() =>
    Object.fromEntries(assignments.map((a) => [a.principalUrn, a.installMode])),
  );

  const { groupedOptions, audiencesQuery, audienceByUrn, memberByUrn } =
    useAudienceOptions(selected);

  const mutation = useSetPluginAssignmentsMutation({
    onSuccess: () => {
      onSaved();
      onOpenChange(false);
    },
    onError: () => {
      toast.error("Failed to update assignments");
    },
  });

  const handleSave = () => {
    const principalUrns = Array.from(new Set(selected));
    mutation.mutate({
      security: { sessionHeaderGramSession: "" },
      request: {
        setPluginAssignmentsForm: {
          pluginId,
          principalUrns,
          installModes: Object.fromEntries(
            principalUrns.map((urn) => [
              urn,
              toSavedInstallMode(modeByUrn[urn] ?? DEFAULT_INSTALL_MODE),
            ]),
          ),
        },
      },
    });
  };

  const handleModeChange = (principalUrns: string[], mode: InstallMode) => {
    setModeByUrn((current) => ({
      ...current,
      ...Object.fromEntries(principalUrns.map((urn) => [urn, mode])),
    }));
  };

  return (
    <>
      <div className="flex-1 overflow-y-auto px-6 py-4">
        <label className="mb-2 block text-sm font-medium">
          Assigned audiences
        </label>
        <MultiSelect
          options={groupedOptions}
          value={selected}
          onValueChange={setSelected}
          placeholder="Select audiences"
          badgeClassName="h-6 gap-1.5 px-1.5 font-sans text-xs normal-case tracking-normal"
          searchable
          hideSelectAll
          modalPopover
          maxCount={20}
          collapseSelectedValues={(values) => {
            const memberUrns = values.filter(
              (urn) => isIndividualMemberPrincipal(urn) && memberByUrn.has(urn),
            );
            if (memberUrns.length <= COLLAPSE_MEMBER_ASSIGNMENTS_AT) {
              return null;
            }

            return {
              values: memberUrns,
              summary: (
                <MemberAssignmentSummary
                  members={individualMemberFacepileForUrns(
                    memberUrns,
                    memberByUrn,
                  )}
                />
              ),
            };
          }}
          popoverClassName="w-[var(--radix-popover-trigger-width)] min-w-0 max-w-none [&_[cmdk-group-heading]]:px-0 [&_[cmdk-group-heading]]:py-1 [&_[cmdk-input-wrapper]]:px-0 [&_[cmdk-item]]:py-1 [&_[cmdk-item]]:pl-2 [&_[cmdk-item]]:pr-0 [&_[data-slot=command-group]]:p-0 [&_[data-slot=command-group]+[data-slot=command-group]]:pt-2 [&_[data-slot=command-list]]:p-0"
        />
        {audiencesQuery.isPending && (
          <Text muted small className="mt-2">
            Loading audiences…
          </Text>
        )}
        {audiencesQuery.isError && (
          <Text small className="mt-2 text-destructive">
            Unable to load audiences. Close the sheet and try again.
          </Text>
        )}
        <Text muted small className="mt-2">
          Select the specific audiences that should receive this plugin.
          Assignments apply when a device next syncs.
        </Text>
        <InstallModeList
          principalUrns={selected}
          modeByUrn={modeByUrn}
          onModeChange={handleModeChange}
          memberByUrn={memberByUrn}
          audienceByUrn={audienceByUrn}
          disabled={mutation.isPending}
        />
      </div>
      <SheetFooter className="px-6 pb-6">
        <Button
          variant="secondary"
          onClick={() => onOpenChange(false)}
          disabled={mutation.isPending}
        >
          Cancel
        </Button>
        <Button onClick={handleSave} disabled={mutation.isPending}>
          {mutation.isPending ? "Saving..." : "Save assignments"}
        </Button>
      </SheetFooter>
    </>
  );
}
