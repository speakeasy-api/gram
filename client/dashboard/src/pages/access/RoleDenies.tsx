import { Input } from "@/components/moon/input";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import { RadioCard, RadioCardGroup } from "@/components/ui/RadioCard";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Text } from "@/components/ui/Text";
import { cn } from "@/lib/utils";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";
import type {
  Disposition,
  Selector,
} from "@gram/client/models/components/selector.js";
import { Ban, Check, Plus } from "lucide-react";
import { useMemo, useState, type JSX } from "react";

import {
  DISPOSITIONS,
  dispositionCopy,
  indexServers,
  toggleDisposition,
  type ServerWithProject,
} from "./mcpAccessModel";
import { computeRuleLabel } from "./roleDialogState";
import {
  addPlatformScopeDeny,
  exclusionCountLabel,
  LEVEL_LABEL,
  LEVELS,
  type Level,
  type McpRow,
  type McpRowView,
  mcpRowKey,
  type PlatformArea,
  removeOtherMcpRule,
  removePlatformDenyRule,
  type RoleDeny,
  setMcpBlock,
  setMcpDispositionBlocked,
  setMcpToolBlocked,
  unblockPlatformAreaRow,
  unblockPlatformScope,
} from "./roleMatrixModel";
import {
  FoldingSection,
  type Grants,
  type ProjectRef,
} from "./roleMatrixParts";
import {
  isProjectFilteredResourceType,
  isProjectScopedResourceType,
} from "./types";
import type { OrgMcpServers } from "./useOrgMcpServers";
import { useServerTools } from "./useServerTools";

const TH =
  "text-eyebrow bg-muted px-4 py-3 text-left shadow-[inset_0_-1px_0_var(--color-border)]";

/** What an exclusion refuses and where, in the words the Exclusions table shows. */
function describeDeny(
  deny: RoleDeny,
  rowName: (deny: RoleDeny & { kind: "mcp-row" | "mcp-tool" }) => string,
  serverName: (serverId: string) => string | undefined,
  projects: ProjectRef[],
): { what: string; where: string; areaKind: "mcp" | "platform" } {
  switch (deny.kind) {
    case "mcp-row":
      return {
        what:
          deny.levels.length === LEVELS.length
            ? "MCP access"
            : `MCP access · ${deny.levels.map((l) => LEVEL_LABEL[l]).join(" and ")}`,
        where: rowName(deny),
        areaKind: "mcp",
      };
    case "mcp-tool":
      return {
        what: deny.tool === "*" ? "All tools" : `Tool ${deny.tool}`,
        where: rowName(deny),
        areaKind: "mcp",
      };
    case "mcp-other": {
      const { selector: s, level } = deny.rule;
      const project = s.projectId
        ? (projects.find((p) => p.id === s.projectId)?.name ??
          "a removed project")
        : undefined;
      const target =
        s.resourceId === "*"
          ? project
            ? `every server in ${project}`
            : "every server"
          : (serverName(s.resourceId) ?? "a removed server");
      // Annotation exclusion on Connect reads directly as "<Annotation> tools".
      if (level === "use" && s.disposition && !s.tool && !s.serverUrl) {
        return {
          what: `${dispositionCopy(s.disposition).label} tools`,
          where: target,
          areaKind: "mcp",
        };
      }
      const parts = [target];
      if (s.tool)
        parts.push(s.tool === "*" ? "all tools" : `the ${s.tool} tool`);
      if (s.disposition) {
        parts.push(
          `${dispositionCopy(s.disposition).label.toLowerCase()} tools`,
        );
      }
      if (s.serverUrl) parts.push(s.serverUrl);
      return {
        what: `MCP access · ${LEVEL_LABEL[level]}`,
        where: parts.join(" · "),
        areaKind: "mcp",
      };
    }
    case "area":
      return {
        what: deny.area.label,
        where: isProjectScopedResourceType(
          deny.area.resourceType as Parameters<
            typeof isProjectScopedResourceType
          >[0],
        )
          ? "all projects"
          : "the whole organization",
        areaKind: "platform",
      };
    case "scope":
      return {
        what: deny.scope.label,
        where: isProjectScopedResourceType(
          deny.scope.resourceType as Parameters<
            typeof isProjectScopedResourceType
          >[0],
        )
          ? `${deny.area.label}, all projects`
          : deny.area.label,
        areaKind: "platform",
      };
    case "rule":
      return {
        what: deny.scope.label,
        where: computeRuleLabel(
          deny.rule.selectors,
          deny.scope.resourceType as Parameters<typeof computeRuleLabel>[1],
          projects,
        ),
        areaKind: "platform",
      };
  }
}

/**
 * The Exclusions section: the single place to view, add, and remove standing
 * refusals on a role. Starts folded on page load with a red count summary.
 */
export function ExclusionsSection({
  denies,
  rowViews,
  areas,
  projects,
  inventory,
  hasPendingMcpDenies = false,
  memberCount,
  onChange,
  defaultOpen = false,
  bare = false,
}: {
  denies: RoleDeny[];
  rowViews: McpRowView[];
  areas: PlatformArea[];
  projects: ProjectRef[];
  inventory: OrgMcpServers;
  /** True when stored MCP deny grants exist while server inventory is still pending or failed. */
  hasPendingMcpDenies?: boolean;
  /** How many members hold the role, for the Add exclusion acknowledgement. */
  memberCount: number;
  onChange: (change: (prev: Grants) => Grants) => void;
  defaultOpen?: boolean;
  bare?: boolean;
}): JSX.Element {
  const [sheetOpen, setSheetOpen] = useState(false);

  const views = useMemo(
    () => new Map(rowViews.map((view) => [mcpRowKey(view.row), view])),
    [rowViews],
  );
  const projectNames = useMemo(
    () => new Map(projects.map((p) => [p.id, p.name])),
    [projects],
  );
  const qualifyProject = projects.length > 1;
  const formatServerName = (view: McpRowView): string => {
    const base = view.server?.gateway ? `${view.name} gateway` : view.name;
    if (!qualifyProject || view.row.kind !== "server") return base;
    const projectName = projectNames.get(view.row.projectId);
    return projectName ? `${base} (${projectName})` : base;
  };
  const rowName = (deny: RoleDeny & { kind: "mcp-row" | "mcp-tool" }) => {
    const view = views.get(mcpRowKey(deny.row));
    if (!view) return "a removed server";
    if (deny.row.kind === "all") return "all servers";
    if (deny.row.kind === "project") return `every server in ${view.name}`;
    return formatServerName(view);
  };
  const serverName = (serverId: string) => {
    const view = views.get(
      mcpRowKey({ kind: "server", serverId, projectId: "" }),
    );
    if (!view) return undefined;
    return formatServerName(view);
  };

  const remove = (deny: RoleDeny) => {
    switch (deny.kind) {
      case "mcp-row":
        return onChange((prev) =>
          deny.levels.reduce(
            (next, level) => setMcpBlock(next, deny.row, level, false),
            prev,
          ),
        );
      case "mcp-tool":
        return onChange((prev) =>
          setMcpToolBlocked(prev, deny.row, deny.tool, false),
        );
      case "mcp-other":
        return onChange((prev) => removeOtherMcpRule(prev, deny.rule));
      case "area":
        return onChange((prev) => unblockPlatformAreaRow(prev, deny.area));
      case "scope":
        return onChange((prev) =>
          unblockPlatformScope(prev, deny.scope.slug as Scope),
        );
      case "rule":
        return onChange((prev) =>
          removePlatformDenyRule(
            prev,
            deny.scope.slug as Scope,
            deny.ruleIndex,
            deny.selectorIndex,
          ),
        );
    }
  };

  const summary =
    denies.length > 0 ? (
      <span className="text-destructive inline-flex items-center gap-1.5">
        <Ban aria-hidden="true" className="size-3.5" />
        {exclusionCountLabel(denies.length)}
      </span>
    ) : hasPendingMcpDenies && !inventory.settled ? (
      <span>
        {inventory.isError ? "MCP exclusions unavailable" : "Loading…"}
      </span>
    ) : (
      <span>None</span>
    );

  const content = (
    <div className="flex flex-col gap-3">
      {denies.length > 0 ? (
        <div className="border-border bg-card overflow-x-auto border">
          <table
            aria-label="Exclusions"
            className="w-full border-collapse text-sm"
          >
            <thead>
              <tr>
                <th scope="col" className={TH}>
                  Excluded
                </th>
                <th scope="col" className={TH}>
                  Where
                </th>
                <th scope="col" className={TH}>
                  Area
                </th>
                <th scope="col" className={TH}>
                  <span className="sr-only">Remove</span>
                </th>
              </tr>
            </thead>
            <tbody className="divide-border divide-y">
              {denies.map((deny) => {
                const { what, where, areaKind } = describeDeny(
                  deny,
                  rowName,
                  serverName,
                  projects,
                );
                return (
                  <tr key={deny.key}>
                    <td className="px-4 py-2.5">
                      <span className="text-destructive inline-flex items-center gap-2 font-medium">
                        <Ban aria-hidden="true" className="size-4 shrink-0" />
                        {what}
                      </span>
                    </td>
                    <td className="text-muted-foreground px-4 py-2.5">
                      {where}
                    </td>
                    <td className="px-4 py-2.5">
                      <Badge variant="neutral" size="sm">
                        {areaKind === "mcp" ? "MCP" : "Platform"}
                      </Badge>
                    </td>
                    <td className="px-4 py-2.5 text-right">
                      <Button
                        variant="tertiary"
                        size="xs"
                        onClick={() => remove(deny)}
                        aria-label={`Remove exclusion: ${what} on ${where}`}
                      >
                        <Button.Text>Remove</Button.Text>
                      </Button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      ) : hasPendingMcpDenies && !inventory.settled ? (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <Text muted small>
            {inventory.isError
              ? "Server exclusions could not be loaded because the MCP server list is unavailable."
              : "Loading server exclusions…"}
          </Text>
          {inventory.isError && (
            <Button
              type="button"
              variant="secondary"
              size="xs"
              onClick={inventory.refetch}
            >
              <Button.Text>Retry</Button.Text>
            </Button>
          )}
        </div>
      ) : (
        <Text muted small>
          No exclusions on this role.
        </Text>
      )}
      {hasPendingMcpDenies && !inventory.settled && denies.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <Text muted small>
            {inventory.isError
              ? "Stored MCP server exclusions are hidden until the server list reloads."
              : "Loading stored MCP server exclusions…"}
          </Text>
          {inventory.isError && (
            <Button
              type="button"
              variant="secondary"
              size="xs"
              onClick={inventory.refetch}
            >
              <Button.Text>Retry</Button.Text>
            </Button>
          )}
        </div>
      )}
      <div>
        <Button
          variant="secondary"
          size="sm"
          onClick={() => setSheetOpen(true)}
        >
          <Button.LeftIcon>
            <Plus aria-hidden="true" />
          </Button.LeftIcon>
          <Button.Text>Add exclusion</Button.Text>
        </Button>
      </div>
      <AddExclusionSheet
        open={sheetOpen}
        onClose={() => setSheetOpen(false)}
        rowViews={rowViews}
        areas={areas}
        projects={projects}
        inventory={inventory}
        memberCount={memberCount}
        onApply={(apply) => {
          onChange(apply);
          setSheetOpen(false);
        }}
      />
    </div>
  );

  if (bare) return content;

  return (
    <FoldingSection
      title="Exclusions"
      description="Standing refusals that win over every grant. Rarely needed: leaving something ungranted already keeps this role from giving it."
      summary={summary}
      defaultOpen={defaultOpen}
    >
      {content}
    </FoldingSection>
  );
}

type ExclusionKind = "server" | "ann" | "tool" | "platform";

function AddExclusionSheet({
  open,
  onClose,
  rowViews,
  areas,
  projects,
  inventory,
  memberCount,
  onApply,
}: {
  open: boolean;
  onClose: () => void;
  rowViews: McpRowView[];
  areas: PlatformArea[];
  projects: ProjectRef[];
  inventory: OrgMcpServers;
  memberCount: number;
  onApply: (apply: (prev: Grants) => Grants) => void;
}): JSX.Element {
  const [kind, setKind] = useState<ExclusionKind>("ann");
  // "server" target
  const [targetRowKey, setTargetRowKey] = useState<string>("all");
  const [selectedLevels, setSelectedLevels] = useState<Level[]>([...LEVELS]);
  // "ann" target
  const [selectedAnns, setSelectedAnns] = useState<Disposition[]>([
    "destructive",
  ]);
  const [annWhereKey, setAnnWhereKey] = useState<string>("all");
  // "tool" target
  const [toolServerId, setToolServerId] = useState<string>("");
  const [toolName, setToolName] = useState<string>("");
  // "platform" target
  const [platformScopeSlug, setPlatformScopeSlug] = useState<string>("");
  const [platformProjectId, setPlatformProjectId] = useState<string>("all");
  // Acknowledgement is bound to the normalized exclusion signature so any
  // edit to the target, levels, annotations, or tool requires re-acknowledging.
  const [acknowledgedKey, setAcknowledgedKey] = useState<string | null>(null);

  const serverIndex = useMemo(
    () => indexServers(inventory.groups),
    [inventory.groups],
  );
  const nonGatewayServerViews = useMemo(
    () =>
      rowViews.filter(
        (view) => view.row.kind === "server" && !view.server?.gateway,
      ),
    [rowViews],
  );
  const projectNameById = useMemo(
    () => new Map(projects.map((p) => [p.id, p.name])),
    [projects],
  );

  const blockablePlatformScopes = useMemo((): {
    area: PlatformArea;
    scope: ScopeDefinition;
  }[] => {
    const list: { area: PlatformArea; scope: ScopeDefinition }[] = [];
    for (const area of areas) {
      for (const scope of [area.view, area.manage, ...area.extras]) {
        if (scope?.exclusionScope) {
          list.push({ area, scope });
        }
      }
    }
    return list;
  }, [areas]);

  const effectiveToolServerId =
    toolServerId ||
    (nonGatewayServerViews[0]?.row.kind === "server"
      ? nonGatewayServerViews[0].row.serverId
      : "");
  const effectiveToolEntry: ServerWithProject | undefined =
    effectiveToolServerId ? serverIndex.get(effectiveToolServerId) : undefined;

  const effectivePlatformScopeSlug =
    platformScopeSlug || (blockablePlatformScopes[0]?.scope.slug ?? "");
  const effectivePlatformChoice = blockablePlatformScopes.find(
    (item) => item.scope.slug === effectivePlatformScopeSlug,
  );

  const targetRowView = rowViews.find(
    (view) => mcpRowKey(view.row) === targetRowKey,
  );
  const isTargetGateway = !!targetRowView?.server?.gateway;
  const availableLevels: readonly Level[] = isTargetGateway
    ? ["view", "manage"]
    : LEVELS;
  const effectiveLevels = selectedLevels.filter((l) =>
    availableLevels.includes(l),
  );

  const annWhereView = rowViews.find(
    (view) => mcpRowKey(view.row) === annWhereKey,
  );

  const qualifyProject = projects.length > 1;
  const describeRowTarget = (view: McpRowView | undefined): string => {
    if (!view || view.row.kind === "all") return "every server";
    if (view.row.kind === "project") return `every server in ${view.name}`;
    const base = view.server?.gateway ? `${view.name} gateway` : view.name;
    if (!qualifyProject) return base;
    const projectName = projectNameById.get(view.row.projectId);
    return projectName ? `${base} (${projectName})` : base;
  };

  const resetAndClose = () => {
    setAcknowledgedKey(null);
    onClose();
  };

  const handleKindChange = (next: string) => {
    setKind(next as ExclusionKind);
    setAcknowledgedKey(null);
  };

  // Compute preview sentence, implication notes, & validity
  let previewWhat = "";
  let previewWhere = "";
  let implicationNote: string | null = null;
  let toolError: string | null = null;
  let canSubmit = false;

  if (kind === "server" && targetRowView) {
    const levelsText =
      effectiveLevels.length === availableLevels.length
        ? "MCP access"
        : `MCP ${effectiveLevels.map((l) => LEVEL_LABEL[l]).join(" and ")}`;
    previewWhat = levelsText;
    previewWhere = describeRowTarget(targetRowView);
    canSubmit = effectiveLevels.length > 0;
    const notes: string[] = [];
    if (
      effectiveLevels.includes("view") &&
      !effectiveLevels.includes("manage")
    ) {
      notes.push("Excluding View also blocks Manage.");
    }
    if (
      (targetRowView.row.kind === "project" ||
        targetRowView.row.kind === "all") &&
      (effectiveLevels.includes("view") || effectiveLevels.includes("manage"))
    ) {
      notes.push("This also blocks gateway View/Manage in that scope.");
    }
    if (notes.length > 0) implicationNote = notes.join(" ");
  } else if (kind === "ann") {
    const labels = selectedAnns.map((d) =>
      dispositionCopy(d).label.toLowerCase(),
    );
    previewWhat =
      labels.length > 0 ? `${labels.join(" and ")} tools` : "selected tools";
    previewWhere = describeRowTarget(annWhereView);
    canSubmit = selectedAnns.length > 0 && !!annWhereView;
  } else if (kind === "tool") {
    const trimmed = toolName.trim();
    const isWildcard = trimmed === "*";
    if (isWildcard) {
      toolError =
        'The "*" wildcard matches every tool. Use "A server, gateway or project" to exclude Connect on the whole server.';
    }
    previewWhat = trimmed && !isWildcard ? `tool ${trimmed}` : "one tool";
    if (effectiveToolEntry) {
      const pName = projectNameById.get(effectiveToolEntry.projectId);
      previewWhere =
        qualifyProject && pName
          ? `${effectiveToolEntry.server.name} (${pName})`
          : effectiveToolEntry.server.name;
    } else {
      previewWhere = "the selected server";
    }
    canSubmit = !!effectiveToolEntry && trimmed.length > 0 && !isWildcard;
  } else if (kind === "platform" && effectivePlatformChoice) {
    const { area, scope } = effectivePlatformChoice;
    previewWhat = scope.label.toLowerCase();
    const projectScoped = isProjectScopedResourceType(
      scope.resourceType as Parameters<typeof isProjectScopedResourceType>[0],
    );
    previewWhere = !projectScoped
      ? "the whole organization"
      : platformProjectId === "all"
        ? "all projects"
        : (projectNameById.get(platformProjectId) ?? "the selected project");
    if (area.view?.slug === scope.slug && area.manage) {
      implicationNote = `Excluding ${scope.label} also blocks ${area.manage.label}.`;
    }
    canSubmit = true;
  }

  const selectionKey = JSON.stringify({
    kind,
    targetRowKey: kind === "server" ? targetRowKey : undefined,
    levels: kind === "server" ? [...effectiveLevels].sort() : undefined,
    anns: kind === "ann" ? [...selectedAnns].sort() : undefined,
    annWhereKey: kind === "ann" ? annWhereKey : undefined,
    toolServerId: kind === "tool" ? effectiveToolServerId : undefined,
    toolName: kind === "tool" ? toolName.trim() : undefined,
    platformScopeSlug:
      kind === "platform" ? effectivePlatformScopeSlug : undefined,
    platformProjectId: kind === "platform" ? platformProjectId : undefined,
  });
  const acknowledged = acknowledgedKey === selectionKey;

  const holders =
    memberCount === 0
      ? "everyone who is given this role"
      : `${memberCount} ${memberCount === 1 ? "member" : "members"}`;

  const handleConfirm = () => {
    if (!canSubmit || !acknowledged) return;
    if (kind === "server" && targetRowView) {
      const row = targetRowView.row;
      // Add only the deny scopes; preserve existing allows/tool selections so
      // removing the exclusion later restores the previous configuration.
      onApply((prev) =>
        effectiveLevels.reduce(
          (next, level) => setMcpBlock(next, row, level, true),
          prev,
        ),
      );
      setAcknowledgedKey(null);
      return;
    }
    if (kind === "ann" && annWhereView) {
      const row = annWhereView.row;
      onApply((prev) =>
        selectedAnns.reduce(
          (next, disposition) =>
            setMcpDispositionBlocked(next, row, disposition, true),
          prev,
        ),
      );
      setAcknowledgedKey(null);
      return;
    }
    if (kind === "tool" && effectiveToolEntry) {
      const row: McpRow & { kind: "server" } = {
        kind: "server",
        serverId: effectiveToolEntry.server.id,
        projectId: effectiveToolEntry.projectId,
      };
      onApply((prev) => setMcpToolBlocked(prev, row, toolName.trim(), true));
      setToolName("");
      setAcknowledgedKey(null);
      return;
    }
    if (kind === "platform" && effectivePlatformChoice) {
      const { scope } = effectivePlatformChoice;
      const resourceType = scope.resourceType as Parameters<
        typeof isProjectScopedResourceType
      >[0];
      const projectScoped = isProjectScopedResourceType(resourceType);
      let selectors: Selector[] | null = null;
      if (projectScoped && platformProjectId !== "all") {
        selectors = isProjectFilteredResourceType(resourceType)
          ? [
              {
                resourceKind: resourceType,
                resourceId: "*",
                projectId: platformProjectId,
              },
            ]
          : [{ resourceKind: resourceType, resourceId: platformProjectId }];
      }
      onApply((prev) =>
        addPlatformScopeDeny(prev, scope.slug as Scope, selectors),
      );
      setAcknowledgedKey(null);
    }
  };

  return (
    <Sheet
      open={open}
      onOpenChange={(next) => {
        if (!next) resetAndClose();
      }}
    >
      <SheetContent className="flex w-[min(34rem,100vw)] flex-col overflow-y-auto sm:max-w-none">
        <SheetHeader>
          <SheetTitle>Add exclusion</SheetTitle>
          <SheetDescription>
            An exclusion wins over every role grant, and no other role can lift
            it. Only a direct grant on the specific resource can override an
            inherited role exclusion.
          </SheetDescription>
        </SheetHeader>

        <div className="flex flex-col gap-5 px-4 pb-6">
          {/* Step 1: What to exclude */}
          <div className="flex flex-col gap-2">
            <div className="text-sm font-medium">1. What to exclude</div>
            <RadioCardGroup
              aria-label="What to exclude"
              value={kind}
              onValueChange={handleKindChange}
            >
              <RadioCard value="server" title="A server, gateway or project">
                Connect, View or Manage on it.
              </RadioCard>
              <RadioCard value="ann" title="Tools by annotation">
                e.g. every destructive tool.
              </RadioCard>
              <RadioCard value="tool" title="One tool">
                A single tool on one server.
              </RadioCard>
              <RadioCard value="platform" title="A platform permission">
                e.g. reading other members&rsquo; messages.
              </RadioCard>
            </RadioCardGroup>
          </div>

          {/* Step 2 & 3 per kind */}
          {kind === "server" && (
            <>
              <div className="flex flex-col gap-2">
                <div className="text-sm font-medium">2. Which</div>
                <div className="flex flex-wrap gap-2">
                  {availableLevels.map((level) => {
                    const active = effectiveLevels.includes(level);
                    return (
                      <button
                        key={level}
                        type="button"
                        aria-pressed={active}
                        onClick={() =>
                          setSelectedLevels((prev) =>
                            prev.includes(level)
                              ? prev.filter((l) => l !== level)
                              : [...prev, level],
                          )
                        }
                        className={cn(
                          "inline-flex h-8 cursor-pointer items-center gap-1.5 border px-2.5 font-mono text-xs uppercase transition-colors",
                          active
                            ? "border-destructive text-destructive"
                            : "border-border text-muted-foreground hover:border-foreground/40",
                        )}
                      >
                        {active && (
                          <Check aria-hidden="true" className="size-3.5" />
                        )}
                        {LEVEL_LABEL[level]}
                      </button>
                    );
                  })}
                </div>
              </div>
              <div className="flex flex-col gap-2">
                <div className="text-sm font-medium">3. Where</div>
                <Select value={targetRowKey} onValueChange={setTargetRowKey}>
                  <SelectTrigger
                    aria-label="Where to exclude"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {rowViews.map((view) => {
                      const key = mcpRowKey(view.row);
                      const label =
                        view.row.kind === "all"
                          ? "Every server"
                          : view.row.kind === "project"
                            ? `Every server in ${view.name}`
                            : `${view.name}${view.server?.gateway ? " gateway" : ""} (${projectNameById.get(view.row.projectId) ?? "Project"})`;
                      return (
                        <SelectItem key={key} value={key}>
                          {label}
                        </SelectItem>
                      );
                    })}
                  </SelectContent>
                </Select>
              </div>
            </>
          )}

          {kind === "ann" && (
            <>
              <div className="flex flex-col gap-2">
                <div className="text-sm font-medium">2. Which</div>
                <div className="flex flex-wrap gap-2">
                  {DISPOSITIONS.map((disposition) => {
                    const active = selectedAnns.includes(disposition);
                    return (
                      <button
                        key={disposition}
                        type="button"
                        aria-pressed={active}
                        onClick={() =>
                          setSelectedAnns((prev) =>
                            toggleDisposition(prev, disposition, !active),
                          )
                        }
                        className={cn(
                          "inline-flex h-8 cursor-pointer items-center gap-1.5 border px-2.5 font-mono text-xs uppercase transition-colors",
                          active
                            ? "border-destructive text-destructive"
                            : "border-border text-muted-foreground hover:border-foreground/40",
                        )}
                      >
                        {active && (
                          <Check aria-hidden="true" className="size-3.5" />
                        )}
                        {dispositionCopy(disposition).label}
                      </button>
                    );
                  })}
                </div>
              </div>
              <div className="flex flex-col gap-2">
                <div className="text-sm font-medium">3. Where</div>
                <Select value={annWhereKey} onValueChange={setAnnWhereKey}>
                  <SelectTrigger
                    aria-label="Where to exclude"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {rowViews
                      .filter((view) => !view.server?.gateway)
                      .map((view) => {
                        const key = mcpRowKey(view.row);
                        const label =
                          view.row.kind === "all"
                            ? "Every server"
                            : view.row.kind === "project"
                              ? `Every server in ${view.name}`
                              : `${view.name} (${projectNameById.get(view.row.projectId) ?? "Project"})`;
                        return (
                          <SelectItem key={key} value={key}>
                            {label}
                          </SelectItem>
                        );
                      })}
                  </SelectContent>
                </Select>
              </div>
            </>
          )}

          {kind === "tool" && (
            <>
              <div className="flex flex-col gap-2">
                <div className="text-sm font-medium">2. Which server</div>
                {nonGatewayServerViews.length === 0 ? (
                  <Text muted small>
                    No MCP servers available to pick a tool from.
                  </Text>
                ) : (
                  <Select
                    value={effectiveToolServerId}
                    onValueChange={(next) => {
                      setToolServerId(next);
                      setToolName("");
                    }}
                  >
                    <SelectTrigger
                      aria-label="Server for tool exclusion"
                      className="w-full"
                    >
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {nonGatewayServerViews.map((view) => {
                        if (view.row.kind !== "server") return null;
                        return (
                          <SelectItem
                            key={view.row.serverId}
                            value={view.row.serverId}
                          >
                            {view.name} (
                            {projectNameById.get(view.row.projectId) ??
                              "Project"}
                            )
                          </SelectItem>
                        );
                      })}
                    </SelectContent>
                  </Select>
                )}
              </div>
              {effectiveToolEntry && (
                <ToolChoiceField
                  entry={effectiveToolEntry}
                  value={toolName}
                  onChange={setToolName}
                  error={toolError}
                />
              )}
            </>
          )}

          {kind === "platform" && (
            <>
              <div className="flex flex-col gap-2">
                <div className="text-sm font-medium">2. Which</div>
                {blockablePlatformScopes.length === 0 ? (
                  <Text muted small>
                    No platform permissions support exclusions.
                  </Text>
                ) : (
                  <Select
                    value={effectivePlatformScopeSlug}
                    onValueChange={(next) => {
                      setPlatformScopeSlug(next);
                      setPlatformProjectId("all");
                    }}
                  >
                    <SelectTrigger
                      aria-label="Platform permission to exclude"
                      className="w-full"
                    >
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {blockablePlatformScopes.map(({ area, scope }) => (
                        <SelectItem key={scope.slug} value={scope.slug}>
                          {area.label} — {scope.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </div>
              {effectivePlatformChoice && (
                <div className="flex flex-col gap-2">
                  <div className="text-sm font-medium">3. Where</div>
                  {isProjectScopedResourceType(
                    effectivePlatformChoice.scope.resourceType as Parameters<
                      typeof isProjectScopedResourceType
                    >[0],
                  ) ? (
                    <Select
                      value={platformProjectId}
                      onValueChange={setPlatformProjectId}
                    >
                      <SelectTrigger
                        aria-label="Where to exclude"
                        className="w-full"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="all">All projects</SelectItem>
                        {projects.map((project) => (
                          <SelectItem key={project.id} value={project.id}>
                            {project.name}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  ) : (
                    <Text muted small>
                      The whole organization
                    </Text>
                  )}
                </div>
              )}
            </>
          )}

          {/* Preview & required acknowledgement */}
          <div className="border-destructive/40 bg-destructive/5 flex flex-col gap-2 border p-3 text-sm">
            <div>
              <span className="font-medium">Exclude {previewWhat}</span> on{" "}
              {previewWhere} for this role.
            </div>
            {implicationNote && (
              <Text muted small>
                {implicationNote}
              </Text>
            )}
            <label className="flex cursor-pointer items-start gap-2">
              <Checkbox
                checked={acknowledged}
                onCheckedChange={(checked) =>
                  setAcknowledgedKey(checked === true ? selectionKey : null)
                }
                className="mt-0.5"
              />
              <span>
                I understand this blocks {holders} across all their roles
                (unless overridden by a direct grant on the specific resource)
              </span>
            </label>
          </div>

          <div className="flex justify-end gap-2">
            <Button variant="secondary" onClick={resetAndClose}>
              <Button.Text>Cancel</Button.Text>
            </Button>
            <Button
              variant="destructive-primary"
              disabled={!canSubmit || !acknowledged}
              onClick={handleConfirm}
            >
              <Button.Text>Add exclusion</Button.Text>
            </Button>
          </div>
        </div>
      </SheetContent>
    </Sheet>
  );
}

/** Step 3 for excluding one tool: lists known tools, or accepts a tool name for dynamic servers. */
function ToolChoiceField({
  entry,
  value,
  onChange,
  error,
}: {
  entry: ServerWithProject;
  value: string;
  onChange: (tool: string) => void;
  error?: string | null;
}): JSX.Element {
  const source = useServerTools(entry);
  const tools = useMemo(
    () =>
      source.status === "ready"
        ? [...source.tools].sort((a, b) => a.name.localeCompare(b.name))
        : [],
    [source],
  );

  return (
    <div className="flex flex-col gap-2">
      <div className="text-sm font-medium">3. Which tool</div>
      {source.status === "loading" ? (
        <Text muted small>
          Loading tools…
        </Text>
      ) : source.status === "ready" && tools.length > 0 ? (
        <Select value={value} onValueChange={onChange}>
          <SelectTrigger aria-label="Tool to exclude" className="w-full">
            <SelectValue placeholder="Choose a tool" />
          </SelectTrigger>
          <SelectContent>
            {tools.map((tool) => (
              <SelectItem key={tool.id} value={tool.name}>
                <span className="font-mono text-xs">{tool.name}</span>
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      ) : (
        <div className="flex flex-col gap-1">
          <Input
            aria-label="Tool name to exclude"
            placeholder="e.g. delete_branch"
            value={value}
            onChange={(e) => onChange(e.target.value)}
          />
          {error && <p className="text-destructive text-xs">{error}</p>}
        </div>
      )}
    </div>
  );
}
