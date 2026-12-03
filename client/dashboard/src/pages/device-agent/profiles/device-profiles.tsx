import { InlineEmptyState } from "@/components/inline-empty-state";
import { Button } from "@/components/ui/Button";
import { Card } from "@/components/ui/Card";
import { Heading } from "@/components/ui/Heading";
import { Input } from "@/components/ui/Input";
import { MoreActions } from "@/components/ui/MoreActions";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { Table, type Column } from "@/components/ui/Table";
import { Text } from "@/components/ui/Text";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import { Skeleton } from "@/components/ui/Skeleton";
import { handleError } from "@/lib/errors";
import { cn } from "@/lib/utils";
import { useOrgRoutes } from "@/routes";
import type { DeviceProfile } from "@gram/client/models/components/deviceprofile.js";
import type { DeviceProfileResolution } from "@gram/client/models/components/deviceprofileresolution.js";
import type { DeviceProfileRule } from "@gram/client/models/components/deviceprofilerule.js";
import type { DeviceProfileRuleWarning } from "@gram/client/models/components/deviceprofilerulewarning.js";
import type { DeviceProfileValueSource } from "@gram/client/models/components/deviceprofilevaluesource.js";
import {
  invalidateAllDeviceProfilePersonCheck,
  useDeviceProfilePersonCheck,
} from "@gram/client/react-query/deviceProfilePersonCheck.js";
import {
  invalidateAllDeviceProfileRules,
  useDeviceProfileRules,
} from "@gram/client/react-query/deviceProfileRules.js";
import {
  invalidateAllDeviceProfiles,
  useDeviceProfiles,
} from "@gram/client/react-query/deviceProfiles.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useReplaceDeviceProfileRulesMutation } from "@gram/client/react-query/replaceDeviceProfileRules.js";
import { useQueryClient } from "@tanstack/react-query";
import { GripVertical, Plus, TriangleAlert } from "lucide-react";
import React, { useMemo, useState } from "react";
import { Link } from "react-router";
import { toast } from "sonner";
import { isEveryoneAssignmentPrincipal } from "@/pages/plugins/principals";
import { AddRuleDialog } from "./add-rule-dialog";
import {
  type AudienceLookups,
  dropTarget,
  moveItem,
  type RuleInput,
  toInputs,
  withNewRule,
  describeAudience,
  harnessLabel,
  layerLabel,
  sortProfiles,
  summarizeProfile,
} from "./profile-model";
import { useAudienceLookups } from "./use-audience-lookups";
import { useCanEditDeviceProfiles } from "./use-can-edit-device-profiles";
import { useRowReorderAnimation } from "./use-row-reorder-animation";

export function DeviceProfilesTab(): React.JSX.Element {
  const canEdit = useCanEditDeviceProfiles();
  const lookups = useAudienceLookups();
  const profilesQuery = useDeviceProfiles(undefined, undefined, {
    throwOnError: false,
  });
  const profiles = useMemo(
    () => sortProfiles(profilesQuery.data?.profiles ?? []),
    [profilesQuery.data?.profiles],
  );

  return (
    <div className="flex flex-col gap-10">
      <RulesSection profiles={profiles} lookups={lookups} canEdit={canEdit} />
      <ProfilesSection
        canEdit={canEdit}
        profiles={profiles}
        isPending={profilesQuery.isPending}
        isError={profilesQuery.isError}
        onRetry={() => void profilesQuery.refetch()}
      />
      {canEdit && <CheckPersonSection lookups={lookups} />}
    </div>
  );
}

function SectionHeading({ children }: { children: React.ReactNode }) {
  return (
    <Heading variant="h4" className="normal-case">
      {children}
    </Heading>
  );
}

function RulesSection({
  profiles,
  lookups,
  canEdit,
}: {
  profiles: DeviceProfile[];
  lookups: AudienceLookups;
  canEdit: boolean;
}): React.JSX.Element {
  const queryClient = useQueryClient();
  const orgRoutes = useOrgRoutes();
  const rulesQuery = useDeviceProfileRules(undefined, undefined, {
    throwOnError: false,
  });
  const warnings = rulesQuery.data?.warnings ?? [];
  const [adding, setAdding] = useState(false);
  // While a reorder or removal saves, the table shows the new list at once
  // so the rows can move into place; the stored list replaces it after.
  const [pending, setPending] = useState<DeviceProfileRule[] | null>(null);
  const rules = pending ?? rulesQuery.data?.rules ?? [];
  const indexById = new Map(rules.map((rule, index) => [rule.id, index]));
  const indexOf = (rule: DeviceProfileRule) => indexById.get(rule.id) ?? 0;
  const revision = rules.map((rule) => rule.id).join(",");
  // The dragged rule and the list it was picked up from. A drag only counts
  // while the list is unchanged: a refetch or save that reorders, adds or
  // removes rules ends it, so a drop never moves a rule by stale positions.
  const [drag, setDrag] = useState<{ id: string; revision: string } | null>(
    null,
  );
  // The gap the drop line sits in: 0 above the first rule, n below the last.
  const [insertAt, setInsertAt] = useState<number | null>(null);
  const reorder = useRowReorderAnimation<HTMLDivElement>(revision);

  const replace = useReplaceDeviceProfileRulesMutation({
    onSuccess: () => {
      void invalidateAllDeviceProfiles(queryClient);
      void invalidateAllDeviceProfilePersonCheck(queryClient);
    },
    onError: (error) => {
      // Changed since it was read: onSettled reloads the stored list.
      if (error instanceof GramError && error.statusCode === 409) {
        toast.error("Rules changed elsewhere");
        return;
      }
      handleError(error, { title: "Rules not saved" });
    },
    onSettled: async () => {
      await invalidateAllDeviceProfileRules(queryClient);
      setPending(null);
    },
  });

  const dragFrom =
    drag && drag.revision === revision && !replace.isPending
      ? (indexById.get(drag.id) ?? null)
      : null;

  const save = (
    next: RuleInput[],
    options: { show?: DeviceProfileRule[]; onSaved?: () => void } = {},
  ) => {
    if (options.show) setPending(options.show);
    replace.mutate(
      {
        request: {
          replaceRulesRequestBody: {
            rules: toInputs(next),
            expectedVersion: rulesQuery.data?.version,
          },
        },
      },
      { onSuccess: () => options.onSaved?.() },
    );
  };

  const move = (from: number, to: number) => {
    if (to < 0 || to >= rules.length || from === to) return;
    const next = moveItem(rules, from, to);
    const rule = rules[from];
    if (rule) reorder.markMoved(rule.id);
    save(next, { show: next });
  };

  const endDrag = () => {
    setDrag(null);
    setInsertAt(null);
  };

  const dropLine = (index: number): "above" | "below" | null => {
    if (dragFrom === null || insertAt === null) return null;
    if (dropTarget(dragFrom, insertAt) === null) return null;
    if (insertAt === index) return "above";
    if (index === rules.length - 1 && insertAt === rules.length) return "below";
    return null;
  };

  const warningsByRule = new Map<string, DeviceProfileRuleWarning[]>();
  for (const warning of warnings) {
    warningsByRule.set(warning.ruleId, [
      ...(warningsByRule.get(warning.ruleId) ?? []),
      warning,
    ]);
  }

  const columns: Column<DeviceProfileRule>[] = [
    {
      key: "position",
      header: "Order",
      width: "72px",
      render: (rule) => (
        <span className="text-muted-foreground flex items-center gap-2 font-mono">
          {canEdit && (
            <GripVertical
              aria-hidden="true"
              className={cn(
                "size-4 shrink-0",
                replace.isPending ? "cursor-wait" : "cursor-grab",
              )}
            />
          )}
          {indexOf(rule) + 1}
        </span>
      ),
    },
    {
      key: "principalUrn",
      header: "Audience",
      width: "minmax(140px, 1fr)",
      render: (rule) => (
        <span className="inline-block max-w-full border px-2 py-0.5 text-sm break-words">
          {describeAudience(rule.principalUrn, lookups)}
        </span>
      ),
    },
    {
      key: "profileName",
      header: "Profile",
      width: "minmax(140px, 1fr)",
      render: (rule) => {
        const ruleWarnings = warningsByRule.get(rule.id) ?? [];
        return (
          <span className="flex min-w-0 flex-wrap items-center gap-x-2">
            <Link
              to={orgRoutes.deviceProfiles.detail.href(rule.profileId)}
              // A link is natively draggable; dragging the row by it would
              // skip the row's pending check.
              draggable={false}
              className="min-w-0 break-words hover:underline"
            >
              {rule.profileName}
            </Link>
            {ruleWarnings.length > 0 && (
              <SimpleTooltip
                tooltip={ruleWarnings.map((w) => w.message).join(" ")}
              >
                <span className="text-default-warning inline-flex shrink-0 items-center gap-1 text-sm">
                  <TriangleAlert aria-hidden="true" className="size-3.5" />
                  Contributes nothing
                </span>
              </SimpleTooltip>
            )}
          </span>
        );
      },
    },
  ];
  const actionsColumn: Column<DeviceProfileRule> = {
    key: "actions",
    header: <span className="sr-only">Actions</span>,
    width: "56px",
    render: (rule) => (
      <MoreActions
        triggerAriaLabel={`Rule ${indexOf(rule) + 1} options`}
        triggerDisabled={replace.isPending}
        actions={[
          {
            label: "Move up",
            icon: "arrow-up",
            disabled: indexOf(rule) === 0,
            onClick: () => move(indexOf(rule), indexOf(rule) - 1),
          },
          {
            label: "Move down",
            icon: "arrow-down",
            disabled: indexOf(rule) === rules.length - 1,
            onClick: () => move(indexOf(rule), indexOf(rule) + 1),
          },
          {
            label: "Remove",
            icon: "trash-2",
            destructive: true,
            separatorBefore: true,
            onClick: () => {
              const next = rules.filter((r) => r.id !== rule.id);
              save(next, {
                show: next,
                onSaved: () => {
                  toast.success("Rule removed");
                },
              });
            },
          },
        ]}
      />
    ),
  };
  if (canEdit) columns.push(actionsColumn);

  const addButton = canEdit ? (
    <Button
      variant="secondary"
      size="sm"
      icon="plus"
      disabled={profiles.length === 0}
      onClick={() => setAdding(true)}
    >
      <Button.Text>Add rule</Button.Text>
    </Button>
  ) : null;

  let body: React.ReactNode;
  if (rulesQuery.isPending) {
    body = <SkeletonTable />;
  } else if (rulesQuery.isError) {
    body = (
      <InlineEmptyState
        icon="triangle-alert"
        heading="Couldn't load rules"
        action={
          <Button variant="secondary" onClick={() => void rulesQuery.refetch()}>
            <Button.Text>Retry</Button.Text>
          </Button>
        }
      />
    );
  } else if (rules.length === 0) {
    body = (
      <InlineEmptyState
        icon="list-ordered"
        heading="No rules yet"
        action={addButton ?? undefined}
      />
    );
  } else {
    body = (
      <>
        <div ref={reorder.containerRef}>
          <Table
            columns={columns}
            data={rules}
            rowKey={(rule) => rule.id}
            renderRow={(rule, rowElement) => {
              const index = indexOf(rule);
              const line = dropLine(index);
              return React.cloneElement(
                rowElement as React.ReactElement<
                  React.HTMLAttributes<HTMLTableRowElement>
                >,
                {
                  "data-reorder-id": rule.id,
                  draggable: canEdit && !replace.isPending,
                  "aria-grabbed": dragFrom === index,
                  className: cn(
                    "bg-card relative transition-opacity",
                    dragFrom === index && "opacity-40",
                    line &&
                      "after:bg-foreground after:pointer-events-none after:absolute after:inset-x-0 after:z-10 after:h-0.5 after:content-['']",
                    line === "above" && "after:-top-px",
                    line === "below" && "after:-bottom-px",
                  ),
                  onDragStart: (event: React.DragEvent) => {
                    if (!canEdit || replace.isPending) {
                      event.preventDefault();
                      return;
                    }
                    event.dataTransfer.effectAllowed = "move";
                    setDrag({ id: rule.id, revision });
                  },
                  onDragOver: (event: React.DragEvent<HTMLElement>) => {
                    if (dragFrom === null) return;
                    event.preventDefault();
                    event.dataTransfer.dropEffect = "move";
                    const box = event.currentTarget.getBoundingClientRect();
                    const below = event.clientY > box.top + box.height / 2;
                    setInsertAt(below ? index + 1 : index);
                  },
                  onDrop: (event: React.DragEvent) => {
                    event.preventDefault();
                    if (
                      !replace.isPending &&
                      dragFrom !== null &&
                      insertAt !== null
                    ) {
                      const to = dropTarget(dragFrom, insertAt);
                      if (to !== null) move(dragFrom, to);
                    }
                    endDrag();
                  },
                  onDragEnd: endDrag,
                } as React.HTMLAttributes<HTMLTableRowElement>,
              );
            }}
          />
        </div>
        {addButton && <div>{addButton}</div>}
      </>
    );
  }

  return (
    <section
      aria-labelledby="device-profile-rules"
      className="flex flex-col gap-3"
    >
      <div className="flex flex-col gap-1">
        <div id="device-profile-rules">
          <SectionHeading>Rules</SectionHeading>
        </div>
        <Text muted small>
          If two profiles apply to the same user, the first rule in the order
          will take precedence.
        </Text>
      </div>
      {body}
      <AddRuleDialog
        open={adding}
        onOpenChange={setAdding}
        profiles={profiles}
        pending={replace.isPending}
        allowEveryone={
          !rules.some((r) => isEveryoneAssignmentPrincipal(r.principalUrn))
        }
        onAdd={(rule) =>
          save(withNewRule(toInputs(rules), rule), {
            onSaved: () => setAdding(false),
          })
        }
      />
    </section>
  );
}

function ProfilesSection({
  canEdit,
  profiles,
  isPending,
  isError,
  onRetry,
}: {
  canEdit: boolean;
  profiles: DeviceProfile[];
  isPending: boolean;
  isError: boolean;
  onRetry: () => void;
}): React.JSX.Element {
  const orgRoutes = useOrgRoutes();
  let body: React.ReactNode;
  if (isPending) {
    body = (
      <div className="grid grid-cols-[repeat(auto-fill,minmax(260px,1fr))] gap-3">
        {["a", "b", "c"].map((key) => (
          <Skeleton key={key}>
            <div className="h-40" />
          </Skeleton>
        ))}
      </div>
    );
  } else if (isError) {
    body = (
      <InlineEmptyState
        icon="triangle-alert"
        heading="Couldn't load profiles"
        action={
          <Button variant="secondary" onClick={onRetry}>
            <Button.Text>Retry</Button.Text>
          </Button>
        }
      />
    );
  } else {
    body = (
      <div className="grid grid-cols-[repeat(auto-fill,minmax(260px,1fr))] gap-3">
        {profiles.map((profile) => (
          <Link
            key={profile.id}
            to={orgRoutes.deviceProfiles.detail.href(profile.id)}
            className="block"
          >
            <Card className="hover:bg-card/70">
              <Card.Title className="leading-snug break-words">
                {profile.name}
              </Card.Title>
              <dl className="grid grid-cols-[96px_1fr] gap-x-2 gap-y-1 text-sm">
                {summarizeProfile(profile).map((row) => (
                  <React.Fragment key={row.label}>
                    <dt className="text-muted-foreground">{row.label}</dt>
                    <dd
                      className={cn(
                        "min-w-0 [overflow-wrap:anywhere]",
                        row.mono && "font-mono text-xs leading-5",
                      )}
                    >
                      {row.value}
                    </dd>
                  </React.Fragment>
                ))}
              </dl>
            </Card>
          </Link>
        ))}
        {canEdit && (
          <Link
            to={orgRoutes.deviceProfiles.new.href()}
            className="text-muted-foreground hover:text-foreground flex min-h-40 flex-col items-center justify-center gap-2 border border-dashed p-4"
          >
            <Plus aria-hidden="true" className="size-5" />
            <span>New profile</span>
          </Link>
        )}
      </div>
    );
  }

  return (
    <section className="flex flex-col gap-3">
      <SectionHeading>Profiles</SectionHeading>
      {body}
    </section>
  );
}

function ruleLabel(
  source: DeviceProfileValueSource,
  lookups: AudienceLookups,
): string {
  return `Rule ${source.position + 1} · ${describeAudience(source.principalUrn, lookups)}`;
}

function uniqueBy<T>(items: T[], key: (item: T) => string): T[] {
  const seen = new Set<string>();
  return items.filter((item) => {
    const k = key(item);
    if (seen.has(k)) return false;
    seen.add(k);
    return true;
  });
}

type ResolutionRow = DeviceProfileResolution & { key: string };

function CheckPersonSection({
  lookups,
}: {
  lookups: AudienceLookups;
}): React.JSX.Element {
  const [email, setEmail] = useState("");
  const [checked, setChecked] = useState("");
  const check = useDeviceProfilePersonCheck({ email: checked }, undefined, {
    enabled: checked !== "",
    throwOnError: false,
    retry: false,
  });

  // A layer whose matching rules set nothing (an empty Default profile) has
  // nothing to show.
  const rows: ResolutionRow[] = (check.data?.resolutions ?? [])
    .filter(
      (resolution) =>
        resolution.provenance.length > 0 ||
        resolution.overriddenRules.length > 0,
    )
    .map((resolution) => ({
      ...resolution,
      key: `${resolution.harness}-${resolution.layer}`,
    }));

  const columns: Column<ResolutionRow>[] = [
    {
      key: "harness",
      header: "Harness",
      width: "1fr",
      render: (row) => harnessLabel(row.harness),
    },
    {
      key: "layer",
      header: "Layer",
      width: "120px",
      render: (row) => layerLabel(row.layer),
    },
    {
      key: "gets",
      header: "Gets",
      width: "1fr",
      render: (row) =>
        uniqueBy(
          [...row.provenance].sort((a, b) => a.position - b.position),
          (source) => source.profileId,
        )
          .map((source) => source.profileName)
          .join(", "),
    },
    {
      key: "because",
      header: "Because",
      width: "2fr",
      render: (row) => {
        const contributing = uniqueBy(
          [...row.provenance].sort((a, b) => a.position - b.position),
          (source) => source.ruleId,
        );
        const overridden = uniqueBy(row.overriddenRules, (s) => s.ruleId);
        return (
          <span className="flex flex-col gap-0.5">
            {contributing.map((source) => (
              <span key={source.ruleId}>{ruleLabel(source, lookups)}</span>
            ))}
            {overridden.map((source) => (
              <span key={source.ruleId} className="text-muted-foreground">
                {ruleLabel(source, lookups)} · Overridden
              </span>
            ))}
          </span>
        );
      },
    },
  ];

  let result: React.ReactNode = null;
  if (checked !== "") {
    if (check.isPending) {
      result = <SkeletonTable />;
    } else if (check.isError) {
      result = (
        <InlineEmptyState
          orientation="horizontal"
          icon="triangle-alert"
          heading="Couldn't check this person"
          action={
            <Button variant="secondary" onClick={() => void check.refetch()}>
              <Button.Text>Retry</Button.Text>
            </Button>
          }
        />
      );
    } else if (rows.length === 0) {
      result = (
        <InlineEmptyState
          orientation="horizontal"
          icon="user-x"
          heading={`No rule matches ${check.data?.email ?? checked}`}
        />
      );
    } else {
      result = <Table columns={columns} data={rows} rowKey={(r) => r.key} />;
    }
  }

  return (
    <section className="flex flex-col gap-3">
      <SectionHeading>Check a person</SectionHeading>
      <div className="bg-card flex flex-col gap-4 border p-4">
        <form
          className="flex flex-wrap items-end gap-2"
          onSubmit={(event) => {
            event.preventDefault();
            const value = email.trim();
            if (value === "") return;
            if (value === checked) void check.refetch();
            setChecked(value);
          }}
        >
          <label className="flex max-w-md flex-1 basis-72 flex-col gap-1.5 text-sm">
            Email
            <Input
              type="email"
              value={email}
              onChange={setEmail}
              placeholder="name@example.com"
            />
          </label>
          <Button type="submit" variant="secondary" disabled={!email.trim()}>
            <Button.Text>Check</Button.Text>
          </Button>
        </form>
        {result}
      </div>
    </section>
  );
}
