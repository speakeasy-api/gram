import { useId, useState, type JSX } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { CheckIcon, SearchIcon, XIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import {
  Command,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import {
  errorMessage,
  listOrganizationMembers,
  searchAPIKeyRevocationTargets,
  type AdminAPIKeyRevocationTarget,
} from "@/lib/gramAdminApi";
import { cn } from "@/lib/utils";

export type TargetScope = "project" | "organization";

// The server caps one revocation at this many projects or organizations.
export const MAX_TARGETS = 100;

// Browsing (no term) asks for the server's maximum page so there is a list
// worth scrolling; a search asks for fewer, best matches first.
const BROWSE_LIMIT = 50;
const SEARCH_LIMIT = 20;

export function InternalBadge(): JSX.Element {
  return (
    <Badge
      variant="outline"
      className="border-amber-500/50 text-amber-700 dark:text-amber-400"
      title="Owned by the Speakeasy staff organization"
    >
      Internal
    </Badge>
  );
}

function keyCount(n: number): string {
  return `${n.toLocaleString()} live ${n === 1 ? "key" : "keys"}`;
}

// Searches projects or organizations by name, slug or exact ID and toggles
// them in and out of the selection. The list stays open so several can be
// picked in a row.
export function TargetPicker({
  scope,
  selected,
  onChange,
  disabled,
}: {
  scope: TargetScope;
  selected: AdminAPIKeyRevocationTarget[];
  onChange: (next: AdminAPIKeyRevocationTarget[]) => void;
  disabled: boolean;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const [term, setTerm] = useState("");
  // With no term the server lists only targets that hold a live key, so the
  // first page is worth scrolling; typing searches every target.
  const browsing = term.trim() === "";
  const limit = browsing ? BROWSE_LIMIT : SEARCH_LIMIT;
  const results = useQuery({
    queryKey: ["apiKeyRevocationTargets", scope, term.trim()],
    queryFn: ({ signal }) =>
      searchAPIKeyRevocationTargets(scope, term, signal, limit),
    enabled: open,
    placeholderData: keepPreviousData,
    throwOnError: false,
  });
  const selectedIds = new Set(selected.map((target) => target.id));
  const noun = scope === "project" ? "project" : "organization";
  const found = results.data?.targets ?? [];
  // While a new query loads, keepPreviousData shows the last response. It may
  // answer a different term, so it gets a neutral heading and no verdict.
  const stale = results.isPlaceholderData;
  // A full page may have more behind it.
  const more = !stale && found.length >= limit;

  function toggle(target: AdminAPIKeyRevocationTarget) {
    if (selectedIds.has(target.id)) {
      onChange(selected.filter((item) => item.id !== target.id));
      return;
    }
    if (selected.length >= MAX_TARGETS) return;
    onChange([...selected, target]);
  }

  return (
    <div className="space-y-3">
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <button
            type="button"
            role="combobox"
            aria-expanded={open}
            aria-label={`Add ${noun}s`}
            disabled={disabled}
            className="border-input bg-background hover:bg-muted/40 focus-visible:ring-ring/50 flex h-10 w-full items-center gap-2 rounded-md border px-3 text-left text-sm shadow-xs outline-none focus-visible:ring-[3px] disabled:opacity-50"
          >
            <SearchIcon
              aria-hidden="true"
              className="size-4 shrink-0 opacity-50"
            />
            <span className="text-muted-foreground truncate">
              Search {noun}s by name, slug or ID
            </span>
          </button>
        </PopoverTrigger>
        <PopoverContent
          className="w-(--radix-popover-trigger-width) p-0"
          align="start"
          sideOffset={6}
        >
          <Command shouldFilter={false}>
            <CommandInput
              placeholder={`Search ${noun}s`}
              value={term}
              onValueChange={setTerm}
            />
            <CommandList className="max-h-[min(60vh,24rem)]">
              {found.length > 0 && (
                <CommandGroup
                  heading={`${scope === "project" ? "Projects" : "Organizations"}${browsing && !stale ? " with live keys" : ""}`}
                >
                  {found.map((target) => {
                    const on = selectedIds.has(target.id);
                    return (
                      <CommandItem
                        key={target.id}
                        value={target.id}
                        onSelect={() => toggle(target)}
                        className="items-start gap-3 py-2"
                      >
                        <span
                          aria-hidden="true"
                          className={cn(
                            "mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-sm border",
                            on
                              ? "border-foreground bg-foreground text-background"
                              : "border-muted-foreground",
                          )}
                        >
                          {on && <CheckIcon className="size-3" />}
                        </span>
                        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                          <span className="flex min-w-0 items-center gap-2">
                            <span className="truncate font-medium">
                              {target.name}
                            </span>
                            {target.internal && <InternalBadge />}
                            <span
                              className={cn(
                                "ml-auto shrink-0 text-xs tabular-nums",
                                target.live_key_count > 0
                                  ? "text-foreground"
                                  : "text-muted-foreground",
                              )}
                            >
                              {keyCount(target.live_key_count)}
                            </span>
                          </span>
                          <span className="text-muted-foreground truncate text-xs">
                            {scope === "project"
                              ? `in ${target.organization_name} · ${target.slug}`
                              : target.slug}
                          </span>
                        </span>
                      </CommandItem>
                    );
                  })}
                </CommandGroup>
              )}
              {results.isError && (
                <p className="text-destructive px-3 py-2 text-sm">
                  {errorMessage(results.error)}
                </p>
              )}
              {(results.isPending || stale) && (
                <p className="text-muted-foreground px-3 py-2 text-sm">
                  Loading...
                </p>
              )}
              {more && (
                <p className="text-muted-foreground px-3 py-2 text-xs">
                  Showing the first {found.length.toLocaleString()}. Type to
                  narrow the list.
                </p>
              )}
              {results.data && !stale && found.length === 0 && (
                <p className="text-muted-foreground px-3 py-2 text-sm">
                  {browsing
                    ? `No ${noun}s have live keys. Type to search them all.`
                    : `No ${noun}s match.`}
                </p>
              )}
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>

      {selected.length === 0 && (
        <p className="text-muted-foreground text-sm">
          Nothing selected yet. Search, then click a result to add it. Click a
          selection to see its members.
        </p>
      )}
      {selected.length > 0 && (
        <ul className="flex flex-wrap gap-2" aria-label={`Selected ${noun}s`}>
          {selected.map((target) => (
            <TargetChip
              key={target.id}
              target={target}
              scope={scope}
              disabled={disabled}
              onRemove={() => toggle(target)}
            />
          ))}
        </ul>
      )}
    </div>
  );
}

// A selected target. Clicking, tapping or pressing Enter on it opens the
// members of its organization, so staff can see who a revocation affects.
function TargetChip({
  target,
  scope,
  disabled,
  onRemove,
}: {
  target: AdminAPIKeyRevocationTarget;
  scope: TargetScope;
  disabled: boolean;
  onRemove: () => void;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const headingId = useId();
  const members = useQuery({
    queryKey: ["organizationMembers", target.organization_id],
    queryFn: () => listOrganizationMembers(target.organization_id),
    // The roster loads the first time the popover opens.
    enabled: open,
    throwOnError: false,
  });
  const list = members.data?.members ?? [];
  const count = members.data
    ? ` (${list.length.toLocaleString()}${members.data.truncated ? "+" : ""})`
    : "";

  function body(): JSX.Element {
    if (members.isError) {
      return (
        <p className="text-destructive px-3 py-2">
          {errorMessage(members.error)}
        </p>
      );
    }
    if (!members.data) {
      return <p className="text-muted-foreground px-3 py-2">Loading...</p>;
    }
    if (list.length === 0) {
      return <p className="text-muted-foreground px-3 py-2">No members</p>;
    }
    return (
      <ul className="divide-y">
        {list.map((member) => (
          <li key={member.id} className="px-3 py-2">
            <div className="truncate font-medium">
              {member.display_name || member.email}
            </div>
            <div className="text-muted-foreground truncate text-xs">
              {member.email}
            </div>
          </li>
        ))}
      </ul>
    );
  }

  return (
    <li className="bg-muted flex items-center gap-1 rounded-md border py-1 pr-1 pl-2.5 text-sm">
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <button
            type="button"
            className="focus-visible:ring-ring flex items-center gap-2 rounded-sm outline-none focus-visible:ring-2"
          >
            <span className="text-muted-foreground text-xs">
              {scope === "project" ? "Project" : "Org"}
            </span>
            <span className="font-medium">{target.name}</span>
            {scope === "project" && (
              <span className="text-muted-foreground text-xs">
                in {target.organization_name}
              </span>
            )}
            {target.internal && <InternalBadge />}
          </button>
        </PopoverTrigger>
        <PopoverContent
          side="bottom"
          align="start"
          aria-labelledby={headingId}
          className="w-80 p-0 text-sm shadow-xl"
        >
          <div
            id={headingId}
            className="border-b px-3 py-2 text-xs font-semibold"
          >
            Members of {target.organization_name}
            {count}
          </div>
          {/* Focusable, so the popover opens with focus here and arrow keys
              scroll a long roster. */}
          <div
            role="region"
            aria-label={`Members of ${target.organization_name}`}
            tabIndex={0}
            className="focus-visible:ring-ring max-h-64 overflow-y-auto outline-none focus-visible:ring-2 focus-visible:ring-inset"
          >
            {body()}
          </div>
        </PopoverContent>
      </Popover>
      <button
        type="button"
        aria-label={`Remove ${target.name}`}
        disabled={disabled}
        onClick={onRemove}
        className="text-muted-foreground hover:text-foreground hover:bg-background rounded p-0.5 disabled:opacity-50"
      >
        <XIcon className="size-4" />
      </button>
    </li>
  );
}
