import { Badge } from "@/components/ui/Badge";
import { Switch } from "@/components/ui/Switch";
import { Text } from "@/components/ui/Text";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import { cn } from "@/lib/utils";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";
import {
  Bot,
  Brain,
  Building2,
  Cpu,
  Fingerprint,
  FolderKanban,
  History,
  Info,
  KeyRound,
  Laptop,
  MessagesSquare,
  Puzzle,
  ScrollText,
  Server,
  Shield,
  Sparkles,
  UserCog,
  Webhook,
  type LucideIcon,
} from "lucide-react";
import { useMemo, type JSX, type ReactNode } from "react";

import {
  groupPlatformAreas,
  type PlatformArea,
  platformAllows,
  platformAreaDenied,
  platformBlock,
  platformLevel,
  setPlatformAllow,
  setPlatformLevel,
  viewBeyondManage,
} from "./roleMatrixModel";
import {
  DeniedBadge,
  DropdownChip,
  type Grants,
  type ProjectRef,
} from "./roleMatrixParts";
import { coverageLabel } from "./roleDialogState";
import { RowAccessPicker } from "./RowAccessPicker";
import { isProjectScopedResourceType } from "./types";

const AREA_ICONS: Record<string, LucideIcon> = {
  org: Building2,
  device_agent: Laptop,
  hooks: Webhook,
  project: FolderKanban,
  mcp_servers: Server,
  environment: KeyRound,
  skill: Sparkles,
  plugin: Puzzle,
  assistant: Bot,
  channels: MessagesSquare,
  inference: Cpu,
  agent: UserCog,
  workload: Fingerprint,
  session: History,
  log: ScrollText,
  team_memory: Brain,
};

/** Whether the area is granted anything at all. */
function areaActive(grants: Grants, area: PlatformArea): boolean {
  return (
    platformLevel(grants, area) !== "none" ||
    area.extras.some((scope) => platformAllows(grants, scope.slug))
  );
}

/** Whether a scope can be narrowed to specific projects from its platform row. */
function scopeCanNarrowToProjects(scope: ScopeDefinition): boolean {
  return (
    scope.slug === "mcp:create" ||
    isProjectScopedResourceType(
      scope.resourceType as Parameters<typeof isProjectScopedResourceType>[0],
    )
  );
}

/**
 * Everything a role or key can see or change outside MCP servers: one list
 * per section, grouped under Organization, Projects, Agents, and Other members' activity.
 * A permission that can be limited to some projects gets an access picker;
 * a plain yes or no gets a Switch. Manage always includes View.
 */
export function RolePlatformRows({
  grants,
  onChange,
  areas,
  projects,
  markAgentIneligible,
  onEditRule,
}: {
  grants: Grants;
  onChange: (change: (prev: Grants) => Grants) => void;
  areas: PlatformArea[];
  projects: ProjectRef[];
  markAgentIneligible: boolean;
  onEditRule: (scope: Scope, ruleIndex: number) => void;
}): JSX.Element | null {
  const groups = useMemo(() => groupPlatformAreas(areas), [areas]);

  if (groups.length === 0) return null;

  return (
    <div className="flex flex-col gap-16">
      {groups.map((group) => (
        <section key={group.id} className="flex flex-col gap-6">
          <div className="flex flex-col gap-1">
            <h3 className="text-display-xs font-thin">{group.title}</h3>
            <Text muted small>
              {group.description}
            </Text>
          </div>
          <div className="@container">
            <div className="border-border divide-border bg-card divide-y border">
              {group.areas.map((area) => (
                <AreaRow
                  key={area.category}
                  area={area}
                  grants={grants}
                  onChange={onChange}
                  projects={projects}
                  markAgentIneligible={markAgentIneligible}
                  onEditRule={onEditRule}
                />
              ))}
            </div>
          </div>
        </section>
      ))}
    </div>
  );
}

function AreaIcon({
  icon: IconComponent,
  active,
}: {
  icon: LucideIcon;
  active: boolean;
}): JSX.Element {
  return (
    <div
      className={cn(
        "flex size-9 shrink-0 items-center justify-center border",
        active
          ? "border-emerald-700 text-emerald-700 dark:border-emerald-500 dark:text-emerald-500"
          : "border-border text-muted-foreground",
      )}
    >
      <IconComponent aria-hidden="true" className="size-4" />
    </div>
  );
}

function AreaRow({
  area,
  grants,
  onChange,
  projects,
  markAgentIneligible,
  onEditRule,
}: {
  area: PlatformArea;
  grants: Grants;
  onChange: (change: (prev: Grants) => Grants) => void;
  projects: ProjectRef[];
  markAgentIneligible: boolean;
  onEditRule: (scope: Scope, ruleIndex: number) => void;
}): JSX.Element {
  const hasLevelPair = !!(area.view && area.manage);
  const level = platformLevel(grants, area);
  const denied = platformAreaDenied(grants, area);
  const active = areaActive(grants, area);
  const icon = AREA_ICONS[area.category] ?? Shield;

  const singles = hasLevelPair
    ? area.extras
    : [
        ...(area.view ? [area.view] : []),
        ...(area.manage ? [area.manage] : []),
        ...area.extras,
      ];
  // With a single permission, its badge sits on the area's own name.
  const only = !hasLevelPair && singles.length === 1 ? singles[0] : undefined;

  const areaSensitive = hasLevelPair
    ? !!(
        (level !== "none" &&
          (area.view?.sensitive || area.category === "environment")) ||
        (level === "manage" && area.manage?.sensitive)
      )
    : !!only?.sensitive && platformAllows(grants, only.slug);

  const movedHere = area.category === "mcp_servers";

  const ineligible =
    markAgentIneligible &&
    [area.view, area.manage, ...area.extras].some(
      (def) => def?.agentEligible === false,
    );

  const isBlocked = (def: ScopeDefinition) =>
    denied || platformBlock(grants, def.slug) === "all";
  const scopeProps = { grants, projects, onEditRule };
  const viewIncluded =
    level === "manage" && viewBeyondManage(grants, area) === undefined;

  /** The picker or switch for a permission that stands on its own. */
  const singleControl = (scope: ScopeDefinition) =>
    scopeCanNarrowToProjects(scope) ? (
      <RowAccessPicker
        def={scope}
        name={scope.label}
        disabled={isBlocked(scope)}
        grants={grants}
        projects={projects}
        onChange={onChange}
      />
    ) : (
      <Switch
        aria-label={scope.label}
        checked={platformAllows(grants, scope.slug)}
        disabled={isBlocked(scope)}
        onCheckedChange={(next) =>
          onChange((prev) => setPlatformAllow(prev, scope.slug as Scope, next))
        }
      />
    );

  /** View or Manage, where Manage carries View along. */
  const levelControl = (key: "view" | "manage", def: ScopeDefinition) => {
    const name = `${key === "view" ? "View" : "Manage"} ${area.label}`;
    if (scopeCanNarrowToProjects(def)) {
      return (
        <RowAccessPicker
          def={def}
          name={name}
          includedBy={key === "view" ? area.manage : undefined}
          disabled={isBlocked(def)}
          grants={grants}
          projects={projects}
          onChange={onChange}
        />
      );
    }
    return (
      <Switch
        aria-label={name}
        checked={key === "view" ? level !== "none" : level === "manage"}
        disabled={isBlocked(def) || (key === "view" && level === "manage")}
        onCheckedChange={(on) =>
          onChange((prev) =>
            setPlatformLevel(
              prev,
              area,
              on ? key : key === "manage" ? "view" : "none",
            ),
          )
        }
      />
    );
  };

  return (
    <div className="flex flex-col gap-4 p-5 @3xl:flex-row @3xl:items-center @3xl:gap-8">
      <div className="flex min-w-0 flex-1 items-start gap-4">
        <AreaIcon icon={icon} active={active && !denied} />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="truncate font-medium">{area.label}</span>
            {areaSensitive && (
              <Badge variant="warning" size="sm">
                Sensitive
              </Badge>
            )}
            {movedHere && (
              <Badge variant="information" size="sm">
                Moved here
              </Badge>
            )}
            {ineligible && (
              <Badge variant="neutral" size="sm">
                Not available to agents
              </Badge>
            )}
            {denied && <DeniedBadge />}
          </div>
          {area.description && (
            <p className="text-muted-foreground text-sm">{area.description}</p>
          )}
          {hasLevelPair && area.view && area.manage && (
            <>
              <RowExclusionChips
                def={area.view}
                label="View"
                heading="Excluded from View"
                {...scopeProps}
              />
              <RowExclusionChips
                def={area.manage}
                label="Manage"
                heading="Excluded from Manage"
                {...scopeProps}
              />
            </>
          )}
          {singles.map((scope) => (
            <RowExclusionChips
              key={scope.slug}
              def={scope}
              label={scope.label}
              heading={only ? "Excluded" : `Excluded from ${scope.label}`}
              {...scopeProps}
            />
          ))}
        </div>
      </div>

      <div className="flex flex-col gap-3 pl-13 @3xl:pl-0">
        {hasLevelPair && area.view && area.manage && (
          <>
            <LabeledControl
              label="View"
              description={[
                area.view.description,
                viewIncluded && "Included in Manage.",
              ]
                .filter(Boolean)
                .join(" ")}
              blocked={isBlocked(area.view) && !denied}
            >
              {levelControl("view", area.view)}
            </LabeledControl>
            <LabeledControl
              label="Manage"
              description={[area.manage.description, "Includes View."]
                .filter(Boolean)
                .join(" ")}
              blocked={isBlocked(area.manage) && !denied}
            >
              {levelControl("manage", area.manage)}
            </LabeledControl>
          </>
        )}
        {singles.map((scope) => (
          <LabeledControl
            key={scope.slug}
            label={scope.label}
            description={scope.description}
            blocked={isBlocked(scope) && !denied}
            sensitive={
              !only && scope.sensitive && platformAllows(grants, scope.slug)
            }
          >
            {singleControl(scope)}
          </LabeledControl>
        ))}
      </div>
    </div>
  );
}

/**
 * A permission's name beside its control. Controls share the list's right edge;
 * View sits above Manage.
 */
function LabeledControl({
  label,
  description,
  blocked,
  sensitive = false,
  children,
}: {
  label: string;
  description?: string;
  blocked: boolean;
  sensitive?: boolean;
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="flex items-center justify-between gap-3 @3xl:justify-end">
      <div className="flex min-w-0 flex-wrap items-center gap-2 text-sm @3xl:shrink-0">
        <span className="inline-flex items-center gap-1.5">
          <span className="text-muted-foreground">{label}</span>
          {description && (
            <SimpleTooltip tooltip={description}>
              <button
                type="button"
                aria-label={`About ${label}: ${description}`}
                className="text-muted-foreground hover:text-foreground inline-flex cursor-help items-center"
              >
                <Info aria-hidden="true" className="size-3.5" />
              </button>
            </SimpleTooltip>
          )}
        </span>
        {sensitive && (
          <Badge variant="warning" size="sm">
            Sensitive
          </Badge>
        )}
        {blocked && <DeniedBadge />}
      </div>
      <div className="flex min-w-0">{children}</div>
    </div>
  );
}

interface RowScopeProps {
  def: ScopeDefinition;
  /** The row's name, for assistive tech. */
  label: string;
  /** Says which permission, where the line holds more than one. */
  heading?: string;
  grants: Grants;
  projects: ProjectRef[];
  onEditRule: (scope: Scope, ruleIndex: number) => void;
}

/** Narrower exclusions on a row, under its description, still editable. */
function RowExclusionChips({
  def,
  label,
  heading = "Excluded",
  grants,
  projects,
  onEditRule,
}: RowScopeProps): JSX.Element | null {
  const rules = grants[def.slug]?.rules ?? [];
  if (!rules.some((r) => r.effect === "deny" && r.selectors !== null)) {
    return null;
  }
  return (
    <div className="mt-2 flex flex-wrap items-center gap-2 text-sm">
      <span className="text-destructive">{heading}</span>
      {rules.map((rule, index) => {
        if (rule.effect !== "deny" || rule.selectors === null) return null;
        const value = coverageLabel(def, rule.selectors, projects);
        return (
          <DropdownChip
            key={rule.id}
            label={`Edit ${label} exclusion`}
            onClick={() => onEditRule(def.slug as Scope, index)}
          >
            <span title={value}>{value}</span>
          </DropdownChip>
        );
      })}
    </div>
  );
}
