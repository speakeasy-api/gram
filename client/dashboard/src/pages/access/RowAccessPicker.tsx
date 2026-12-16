import { Input } from "@/components/ui/Input";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/Popover";
import { cn } from "@/lib/utils";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";
import type { Selector } from "@gram/client/models/components/selector.js";
import { Check, ChevronDown } from "lucide-react";
import { useState, type JSX } from "react";

import { coverageLabel, selectorIdentity } from "./roleDialogState";
import {
  type Coverage,
  platformCoverage,
  setPlatformAllow,
  setPlatformSelectors,
} from "./roleMatrixModel";
import type { Grants, ProjectRef } from "./roleMatrixParts";
import { isProjectSelectableResourceType, type ResourceType } from "./types";
import { useOrgAssistants } from "./useOrgAssistants";

/** Past this many projects the list gets a search box. */
const SEARCH_THRESHOLD = 8;

/** The selector that grants a permission on one whole project. */
function projectSelector(def: ScopeDefinition, projectId: string): Selector {
  const resourceKind = def.resourceType as Selector["resourceKind"];
  return isProjectSelectableResourceType(def.resourceType as ResourceType)
    ? { resourceKind, resourceId: projectId }
    : { resourceKind, resourceId: "*", projectId };
}

interface RowAccessPickerProps {
  def: ScopeDefinition;
  /** Names the control for assistive tech, e.g. "View Projects". */
  name: string;
  grants: Grants;
  projects: ProjectRef[];
  /** Manage, on a View row: View can widen what Manage covers, not shrink it. */
  includedBy?: ScopeDefinition;
  disabled: boolean;
  onChange: (change: (prev: Grants) => Grants) => void;
}

/**
 * Whether a permission is granted, and where, as one control: no access, every
 * project, or the projects ticked in the list. Every choice applies at once to
 * the role being edited, which is saved from the page.
 */
export function RowAccessPicker(props: RowAccessPickerProps): JSX.Element {
  const { def, name, grants, projects, includedBy, disabled } = props;
  const [open, setOpen] = useState(false);
  const floor = includedBy && platformCoverage(grants, includedBy.slug);
  const effective = includedBy
    ? platformCoverage(grants, def.slug, includedBy.slug)
    : platformCoverage(grants, def.slug);
  const value =
    effective === undefined
      ? "No access"
      : coverageLabel(def, effective, projects);

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          // Manage everywhere leaves View nothing to add.
          disabled={disabled || floor === null}
          aria-label={`${name}: ${value}`}
          className={cn(
            "border-border focus-visible:ring-ring inline-flex h-8 max-w-full min-w-44 items-center justify-between gap-1 border px-2 text-sm focus-visible:ring-1 focus-visible:outline-none",
            // One width for ordinary names; longer ones widen it before they cut off.
            "@3xl:max-w-md @3xl:min-w-64",
            "enabled:hover:border-foreground/40 enabled:cursor-pointer disabled:cursor-not-allowed disabled:opacity-60",
            effective === undefined && "text-muted-foreground",
          )}
        >
          <span className="truncate" title={value}>
            {value}
          </span>
          <ChevronDown aria-hidden="true" className="size-3.5 shrink-0" />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        aria-label={name}
        className="w-auto max-w-md min-w-(--radix-popover-trigger-width) p-0"
      >
        <PickerBody {...props} floor={floor} onClose={() => setOpen(false)} />
      </PopoverContent>
    </Popover>
  );
}

function PickerBody({
  def,
  grants,
  projects,
  floor,
  onChange,
  onClose,
}: RowAccessPickerProps & {
  floor: Coverage;
  onClose: () => void;
}): JSX.Element {
  const [search, setSearch] = useState("");
  const scope = def.slug as Scope;
  const isAssistant = def.resourceType === "assistant";
  const inventory = useOrgAssistants(isAssistant);

  const own = platformCoverage(grants, scope);
  const picked = new Set((own ?? []).map(selectorIdentity));
  const included = new Set((floor ?? []).map(selectorIdentity));

  const toggle = (selector: Selector) =>
    onChange((prev) => {
      const id = selectorIdentity(selector);
      // From "All projects", ticking one means only that one.
      const current = platformCoverage(prev, scope) ?? [];
      const rest = current.filter((s) => selectorIdentity(s) !== id);
      return setPlatformSelectors(
        prev,
        scope,
        rest.length === current.length ? [...current, selector] : rest,
      );
    });

  const query = search.trim().toLowerCase();
  const rows = projects.flatMap((project) => {
    const assistants =
      inventory.groups.find((g) => g.projectId === project.id)?.assistants ??
      [];
    if (project.name.toLowerCase().includes(query)) {
      return [{ project, assistants }];
    }
    const matching = assistants.filter((a) =>
      a.name.toLowerCase().includes(query),
    );
    return matching.length > 0 ? [{ project, assistants: matching }] : [];
  });

  const searchable = isAssistant || projects.length > SEARCH_THRESHOLD;

  return (
    <>
      <div role="radiogroup" aria-label="Access" className="p-1">
        <PickerRow
          role="radio"
          label={floor ? "Same as Manage" : "No access"}
          checked={own === undefined}
          onSelect={() => {
            onChange((prev) => setPlatformAllow(prev, scope, false));
            onClose();
          }}
        />
        <PickerRow
          role="radio"
          label={coverageLabel(def, null, projects)}
          checked={own === null}
          onSelect={() => {
            onChange((prev) => setPlatformAllow(prev, scope, true));
            onClose();
          }}
        />
      </div>
      <div
        role="group"
        aria-label={isAssistant ? "Projects and assistants" : "Projects"}
        className="border-border border-t"
      >
        {searchable && (
          <div className="p-1 pb-0">
            <Input
              value={search}
              onChange={setSearch}
              placeholder="Search…"
              aria-label={
                isAssistant
                  ? "Search projects and assistants"
                  : "Search projects"
              }
            />
          </div>
        )}
        <div className="max-h-64 overflow-y-auto p-1">
          {rows.map(({ project, assistants }) => {
            const selector = projectSelector(def, project.id);
            const id = selectorIdentity(selector);
            const projectOn = picked.has(id) || included.has(id);
            return (
              <div key={project.id}>
                <PickerRow
                  role="checkbox"
                  label={project.name}
                  checked={projectOn}
                  note={included.has(id) ? "via Manage" : undefined}
                  disabled={included.has(id)}
                  onSelect={() => toggle(selector)}
                />
                {assistants.map((assistant) => {
                  const one: Selector = {
                    resourceKind: "assistant",
                    resourceId: assistant.id,
                  };
                  const oneId = selectorIdentity(one);
                  const covered = projectOn || included.has(oneId);
                  return (
                    <PickerRow
                      role="checkbox"
                      key={assistant.id}
                      nested
                      label={assistant.name}
                      checked={covered || picked.has(oneId)}
                      // The whole project already covers it.
                      disabled={covered}
                      onSelect={() => toggle(one)}
                    />
                  );
                })}
              </div>
            );
          })}
          {rows.length === 0 && (
            <p className="text-muted-foreground px-2 py-1.5 text-sm">
              {query ? "No matches" : "No projects yet"}
            </p>
          )}
          {isAssistant && !inventory.settled && (
            <p className="text-muted-foreground px-2 py-1.5 text-sm">
              {inventory.isError ? (
                <>
                  Couldn&apos;t load assistants.{" "}
                  <button
                    type="button"
                    className="cursor-pointer underline"
                    onClick={inventory.refetch}
                  >
                    Retry
                  </button>
                </>
              ) : (
                "Loading assistants…"
              )}
            </p>
          )}
        </div>
      </div>
    </>
  );
}

/**
 * One line of the picker. Levels and projects look alike: a name, and a tick
 * at the far end when it is on.
 */
function PickerRow({
  role,
  label,
  note,
  checked,
  disabled = false,
  nested = false,
  onSelect,
}: {
  /** A level replaces the others; projects add up. */
  role: "radio" | "checkbox";
  label: string;
  note?: string;
  checked: boolean;
  disabled?: boolean;
  nested?: boolean;
  onSelect: () => void;
}): JSX.Element {
  return (
    <button
      type="button"
      role={role}
      aria-checked={checked}
      aria-label={label}
      disabled={disabled}
      onClick={onSelect}
      className={cn(
        "flex h-8 w-full items-center gap-2 px-2 text-left text-sm focus-visible:outline-none",
        "enabled:hover:bg-accent enabled:focus-visible:bg-accent enabled:cursor-pointer",
        "disabled:text-muted-foreground",
        nested && "pl-6",
      )}
    >
      <span className="min-w-0 flex-1 truncate" title={label}>
        {label}
      </span>
      {note && (
        <span className="text-muted-foreground shrink-0 text-xs">{note}</span>
      )}
      {checked && <Check aria-hidden="true" className="size-4 shrink-0" />}
    </button>
  );
}
