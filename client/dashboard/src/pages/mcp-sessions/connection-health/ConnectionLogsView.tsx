import { useFilterState, type OptionsById } from "@/components/filters";
import {
  chipLabel,
  customDateRangeBounds,
  isDimensionAtDefault,
  type FilterValue,
} from "@/components/filters/filter-schema";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { Page } from "@/components/page-layout";
import { Button } from "@/components/ui/Button";
import type { Action } from "@/components/ui/MoreActions";
import { useRoutes } from "@/routes";
import { ArrowRight, RefreshCw, X } from "lucide-react";
import { RequireScope } from "@/components/require-scope";
import { useOrganization } from "@/contexts/Auth";
import { useIsCurrentOrganization } from "@/hooks/useIsCurrentOrganization";
import { FeatureName } from "@gram/client/models/components/setproductfeaturerequestbody.js";
import { useFeaturesSetMutation } from "@gram/client/react-query/featuresSet.js";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo } from "react";
import { Link, useSearchParams } from "react-router";
import { toast } from "sonner";
import {
  CONNECTION_HEALTH_QUERY_ROOT,
  useAttemptCounts,
  useAttemptHere,
  useConnectionAttempts,
  useRangeClock,
} from "./api";
import { useProjectProviders } from "../providers";
import { AttemptDetailSheet } from "./AttemptDetailSheet";
import {
  AttemptsFooter,
  AttemptsSkeleton,
  AttemptsTable,
} from "./AttemptsTable";
import { LogFilterSheet } from "./LogFilterSheet";
import { usePeopleHidden } from "./peopleHidden";
import { PeopleHiddenNotice } from "./PeopleHiddenNotice";
import {
  ATTEMPT_PARAM,
  LOG_FILTERS,
  LOG_FILTERS_WITHOUT_PEOPLE,
  LOG_FILTERS_WITHOUT_SERVER,
  LOG_FILTERS_WITHOUT_SERVER_OR_PEOPLE,
  DEFAULT_LOG_RANGE,
  LOG_PARAMS,
  presetValue,
  resolveWindow,
  TIME_RANGE_PRESETS,
  type TimeRangePreset,
  UNLISTED_APP,
  RETENTION_MS,
  SEARCH_PARAM,
  startsBeforeRetention,
  toAttemptFilters,
  useSetSearchParam,
  withoutPeople,
  withVersionOfApp,
  isVersionOfApp,
  versionsOfApp,
  type LogFilterValues,
} from "./filters";
import {
  formatDayMonth,
  formatSince,
  OUTCOME_LABELS,
  plural,
  STEP_LABELS,
  type ServerNoun,
} from "./format";
import {
  ATTEMPT_OUTCOMES,
  FILTER_STEPS,
  type AttemptFacets,
  type AttemptFilters,
  type AttemptRow,
  type FacetValue,
} from "./types";

const EMPTY_FILTERS: AttemptFilters = {};

/** The next range to try when one is empty. */
const WIDER_RANGE: Partial<Record<string, TimeRangePreset>> = {
  "1h": "1d",
  "4h": "1d",
  "1d": "7d",
  "7d": "30d",
  custom: "1d",
};
const SHEET_PARAMS = [ATTEMPT_PARAM];

const REFERENCE_PATTERN =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
/** Only hex and dashes, such as a reference's first characters. */
const PARTIAL_REFERENCE = /^[0-9a-f-]+$/i;

/** The search as a reference: without the "Reference:" label, quotes or a final period, and with dashes. */
function referenceText(search: string): string {
  const unquoted = (t: string) =>
    t.trim().replace(/^["'“‘`]+|["'”’`.,;]+$/g, "");
  const text = unquoted(unquoted(search).replace(/^reference:/i, ""));
  return /^[0-9a-f]{32}$/i.test(text)
    ? text.replace(/^(.{8})(.{4})(.{4})(.{4})(.{12})$/, "$1-$2-$3-$4-$5")
    : text;
}

const OUTCOME_SENTENCE: Partial<Record<string, string>> = {
  connected: "connected",
  failed: "failed",
  blocked: "was blocked",
  declined: "was declined",
  didnt_finish: "was left unfinished",
};

function facetOptions(values: FacetValue[] | undefined, unnamed?: string) {
  return (values ?? []).map((v) => ({
    value: v.value,
    label: v.label ?? unnamed ?? v.value,
  }));
}

/** Facets cap at 100 values, so add the filtered ones the unfiltered list missed. */
function withMissing(
  base: AttemptFacets | undefined,
  extra: AttemptFacets | undefined,
): AttemptFacets | undefined {
  if (!base || !extra) return base ?? extra;
  const merged = { ...base };
  for (const key of Object.keys(base) as (keyof AttemptFacets)[]) {
    const seen = new Set(base[key].map((v) => v.value));
    merged[key] = [
      ...base[key],
      ...extra[key].filter((v) => !seen.has(v.value)),
    ];
  }
  return merged;
}

function optionsFrom(
  facets: AttemptFacets | undefined,
  app: string | null,
): OptionsById {
  return {
    outcome: ATTEMPT_OUTCOMES.map((o) => ({
      value: o,
      label: OUTCOME_LABELS[o],
    })),
    step: FILTER_STEPS.map((s) => ({ value: s, label: STEP_LABELS[s] })),
    server: facetOptions(facets?.servers, "Removed server"),
    // Attempts with no known person are found by network instead.
    person: facetOptions(facets?.people.filter((v) => v.value !== "")),
    service: facetOptions(facets?.services),
    app: facetOptions(
      facets?.apps.map((v) =>
        v.value === ""
          ? { ...v, value: UNLISTED_APP, label: v.label ?? "Unlisted app" }
          : v,
      ),
    ),
    appVersion: facetOptions(versionsOfApp(facets?.appVersions, app)),
    message: facetOptions(facets?.reasons),
    network: facetOptions(facets?.networks),
  };
}

/** Matches free text to people, else servers, else gateway members (the API filters by id). */
type SearchResult = AttemptFilters | "no-match" | "too-broad" | null;

/** The API takes at most this many values per filter. */
const MAX_FILTER_VALUES = 50;

/** Search narrows a filter it shares a field with, never widens it. */
function searchFilters(
  text: string,
  facets: AttemptFacets | undefined,
  base: AttemptFilters,
  peopleHidden: boolean,
): SearchResult {
  const q = text.trim().toLowerCase();
  if (!q) return null;
  const fields = [
    ["people", facets?.people],
    ["serverIds", facets?.servers],
    ["memberIds", facets?.members],
  ] as const;
  for (const [key, values] of fields) {
    if (peopleHidden && key === "people") continue;
    const set = base[key];
    const hits = (values ?? [])
      .filter(
        (v) =>
          v.value !== "" &&
          (v.label ?? v.value).toLowerCase().includes(q) &&
          (!set || set.includes(v.value)),
      )
      .map((v) => v.value);
    if (hits.length === 0) continue;
    return hits.length > MAX_FILTER_VALUES ? "too-broad" : { [key]: hits };
  }
  return "no-match";
}

/** The current filters, with the server set, for the provider's own view. */
function withServer(params: URLSearchParams, serverId: string): string {
  const next = new URLSearchParams();
  for (const key of LOG_PARAMS) {
    const value = params.get(key);
    if (value !== null) next.set(key, value);
  }
  next.set("server", serverId);
  return next.toString();
}

function rangePhrase(values: LogFilterValues, options: OptionsById): string {
  const dim = LOG_FILTERS[0];
  const label = chipLabel(dim, values.date, options.date);
  return values.date.customRange
    ? "this time range"
    : `the ${label.toLowerCase()}`;
}

/** Connection Logs: what happened, attempt by attempt. */
export function ConnectionLogsView({
  providerId,
  serverId,
  serverNoun = "server",
  peopleNoticeAbove = false,
}: {
  providerId: string;
  /** Scopes the view to one server or gateway (its own tab), with no chip for it. */
  serverId?: string;
  serverNoun?: ServerNoun;
  /** The page already says people are hidden. */
  peopleNoticeAbove?: boolean;
}): JSX.Element {
  const routes = useRoutes();
  const { providers } = useProjectProviders();
  const filters = useFilterState(LOG_FILTERS);
  // A version of another app matches nothing, so it is not sent and leaves the URL.
  const appValues = useMemo(
    () => withVersionOfApp(filters.values),
    [filters.values],
  );
  const foreignVersion = appValues !== filters.values;
  const [searchParams, setSearchParams] = useSearchParams();
  const search = searchParams.get(SEARCH_PARAM) ?? "";
  const openReference = searchParams.get(ATTEMPT_PARAM);
  const { preset, customRange } = appValues.date;
  // Presets resolve against a clock that moves on a new range or Refresh.
  const picked = customDateRangeBounds(appValues.date);
  const [now, tick] = useRangeClock(
    preset ?? `${picked?.from.getTime()}-${picked?.to.getTime()}`,
  );
  const window = useMemo(
    () => resolveWindow(appValues.date, now),
    [appValues.date, now],
  );
  const beforeRetention = startsBeforeRetention(window, now);
  const scope = useMemo(
    () => ({ providerId, serverId }),
    [providerId, serverId],
  );
  // Labels come from unfiltered counts so a chip keeps its name, also in a link over the limit.
  const optionCounts = useAttemptCounts(scope, window, EMPTY_FILTERS, {
    enabled: !beforeRetention,
  });
  // The unfiltered read is never refused, so it says whether people are hidden.
  const peopleHidden = usePeopleHidden(optionCounts.data);
  const values = useMemo(
    () => (peopleHidden ? withoutPeople(appValues) : appValues),
    [peopleHidden, appValues],
  );
  // The API takes at most 50 servers and 50 people; a longer link is not sent.
  // A server's own tab does not apply the server filter, so only people count there.
  const tooMany =
    (!serverId && values.server.length > MAX_FILTER_VALUES) ||
    values.person.length > MAX_FILTER_VALUES;
  // A preset these logs don't offer would label a range that is not queried.
  const unsupportedPreset =
    !customRange &&
    preset !== null &&
    !(TIME_RANGE_PRESETS as readonly string[]).includes(preset);
  const { setValue, clearValue } = filters;
  useEffect(() => {
    if (unsupportedPreset) setValue("date", presetValue(DEFAULT_LOG_RANGE));
  }, [unsupportedPreset, setValue]);
  useEffect(() => {
    if (foreignVersion) clearValue("appVersion");
  }, [foreignVersion, clearValue]);

  const baseFilters = useMemo(() => {
    const parsed = toAttemptFilters(values);
    return serverId ? { ...parsed, serverIds: undefined } : parsed;
  }, [values, serverId]);
  // One server filter also narrows the read itself, so someone who manages
  // only that server sees everyone's attempts on it, as on its own tab.
  const readScope = useMemo(() => {
    const only = baseFilters.serverIds;
    return !serverId && only?.length === 1
      ? { providerId, serverId: only[0] }
      : scope;
  }, [baseFilters.serverIds, providerId, scope, serverId]);
  const searchedReference = referenceText(search);
  const isReference = REFERENCE_PATTERN.test(searchedReference);

  const counts = useAttemptCounts(readScope, window, baseFilters, {
    enabled: !beforeRetention && !tooMany,
  });
  const optionFacets = optionCounts.data?.facets;
  const filteredFacets = counts.data?.facets;
  // Search matches against the filtered counts, so a narrow filter finds rarer names.
  const searchFacets = counts.isPlaceholderData
    ? undefined
    : counts.data?.facets;
  const textFilters: SearchResult | "pending" =
    isReference || !search.trim()
      ? null
      : searchFacets
        ? searchFilters(search, searchFacets, baseFilters, peopleHidden)
        : "pending";
  const searchBlocked =
    textFilters === "no-match" ||
    textFilters === "too-broad" ||
    textFilters === "pending";
  const searching = typeof textFilters === "object" && !!textFilters;
  // Only whole references are looked up, so a partial one is not reported as no attempts.
  const partialReference =
    textFilters === "no-match" && PARTIAL_REFERENCE.test(searchedReference);
  const listFilters = useMemo<AttemptFilters>(
    () =>
      textFilters && typeof textFilters === "object"
        ? { ...baseFilters, ...textFilters }
        : baseFilters,
    [baseFilters, textFilters],
  );
  const searchedCounts = useAttemptCounts(readScope, window, listFilters, {
    enabled: !beforeRetention && !tooMany && searching,
  });

  const list = useConnectionAttempts(readScope, window, listFilters, {
    enabled: !beforeRetention && !tooMany && !isReference && !searchBlocked,
  });
  const {
    query: reference,
    attempt: referenceHere,
    failed: referenceFailed,
    isPending: referencePending,
    retry: retryReference,
  } = useAttemptHere(
    isReference ? searchedReference : null,
    providerId,
    serverId,
  );

  const optionsById = useMemo(
    () => optionsFrom(withMissing(optionFacets, filteredFacets), values.app),
    [optionFacets, filteredFacets, values.app],
  );

  const setParam = useSetSearchParam(SHEET_PARAMS);

  const resetAll = () =>
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        for (const key of [...LOG_PARAMS, "af"]) next.delete(key);
        return next;
      },
      { replace: true },
    );

  const rowActions = useCallback(
    (row: AttemptRow): Action[] => {
      const actions: Action[] = [
        {
          icon: "panel-right-open",
          label: "View details",
          onClick: () => setParam(ATTEMPT_PARAM, row.id),
        },
        {
          icon: "copy",
          label: "Copy reference",
          onClick: () => {
            void navigator.clipboard
              .writeText(row.id)
              .then(() => toast.success("Reference copied"));
          },
        },
      ];
      // One URL update: a reference search would otherwise hide the filtered list.
      const showOnly = (key: "person" | "server", value: string) =>
        setSearchParams(
          (prev) => {
            const next = new URLSearchParams(prev);
            next.set(key, value);
            if (isReference) next.delete(SEARCH_PARAM);
            return next;
          },
          { replace: true },
        );
      const person = peopleHidden ? undefined : row.person;
      if (person) {
        const urn = person.subjectUrn;
        actions.push({
          icon: "user",
          label: "Filter logs to this person",
          separatorBefore: true,
          onClick: () => showOnly("person", urn),
        });
      }
      if (row.server && !serverId) {
        const id = row.server.id;
        actions.push({
          icon: "server",
          label: "Filter logs to this server",
          separatorBefore: !person,
          onClick: () => showOnly("server", id),
        });
      }
      return actions;
    },
    [isReference, peopleHidden, serverId, setParam, setSearchParams],
  );

  // Counts run whenever the list may be blocked by search, so they answer first.
  const latest = isReference
    ? reference.data
    : (counts.data ?? list.data?.pages[0] ?? optionCounts.data);
  const viewerScope = latest?.viewerScope;
  const loggingEnabled = latest?.loggingEnabled ?? true;
  const rows: AttemptRow[] = useMemo(() => {
    if (isReference) return referenceHere ? [referenceHere] : [];
    if (searchBlocked) return [];
    return list.data?.pages.flatMap((p) => p.attempts ?? []) ?? [];
  }, [isReference, referenceHere, list.data, searchBlocked]);

  const total = isReference
    ? rows.length
    : beforeRetention
      ? undefined
      : textFilters === "no-match"
        ? partialReference
          ? undefined
          : 0
        : searchBlocked
          ? undefined
          : searching
            ? searchedCounts.isPlaceholderData
              ? undefined
              : searchedCounts.data?.totalAttempts
            : counts.data?.totalAttempts;

  const countText = !loggingEnabled
    ? null
    : isReference
      ? referencePending || referenceFailed
        ? null
        : rows[0]
          ? rows[0].count > 1
            ? `1 match · stands for ${plural(rows[0].count, "attempt")}`
            : "1 match"
          : "No match"
      : total === undefined
        ? null
        : plural(total, "attempt");

  const schema = serverId
    ? peopleHidden
      ? LOG_FILTERS_WITHOUT_SERVER_OR_PEOPLE
      : LOG_FILTERS_WITHOUT_SERVER
    : peopleHidden
      ? LOG_FILTERS_WITHOUT_PEOPLE
      : LOG_FILTERS;
  const setFilter = (id: string, value: FilterValue) => {
    // Changing or clearing the app drops a version that is not the new app's, in one URL update.
    if (id === "app" && values.appVersion) {
      const app = value as string | null;
      if (!app || !isVersionOfApp(values.appVersion, app)) {
        filters.setValues({ app, appVersion: null });
        return;
      }
    }
    filters.setValue(id as keyof LogFilterValues, value as never);
  };
  const organization = useOrganization();
  const { fetchNextPage } = list;
  const loadMore = useCallback(async () => {
    await fetchNextPage();
  }, [fetchNextPage]);
  // A range picked on the calendar has no words of its own; its chip names the days.
  const chipValues = useMemo(() => {
    const { customRange, customLabel } = values.date;
    if (!customRange || customLabel) return values;
    const bounds = customDateRangeBounds(values.date) ?? customRange;
    const end = new Date(bounds.to.getTime() - 1);
    const from = formatDayMonth(customRange.from.toISOString());
    const to = formatDayMonth(end.toISOString());
    return {
      ...values,
      date: {
        ...values.date,
        customLabel: from === to ? from : `${from} – ${to}`,
      },
    };
  }, [values]);
  const filtersActive = schema.some(
    (dim) =>
      dim.kind !== "daterange" &&
      !isDimensionAtDefault(
        dim,
        values[dim.id as keyof LogFilterValues] as FilterValue,
      ),
  );

  const refresh = () => {
    tick();
    // A reference or a picked range keeps its key, so it refetches instead.
    if (isReference) void reference.refetch();
    else if (values.date.customRange && !beforeRetention) {
      void optionCounts.refetch();
      // refetch ignores enabled, so an over-limit link is never sent.
      if (tooMany) return;
      void counts.refetch();
      void list.refetch();
      if (searching) void searchedCounts.refetch();
    }
  };
  const isFetching = isReference
    ? reference.isFetching
    : list.isFetching || counts.isFetching;

  let body: JSX.Element;
  const countsFailed = textFilters === "pending" && counts.isError;
  const isError = isReference ? referenceFailed : list.isError || countsFailed;
  const isPending = isReference ? referencePending : list.isPending;
  if (!loggingEnabled) {
    body = (
      <InlineEmptyState
        icon="file-x"
        heading="Connection Logs needs logging"
        description={`Logging is off for ${organization.name || "this organization"}, so connection attempt logs are not kept. Turning it on starts logging from that moment.`}
        action={<EnableLoggingAction />}
      />
    );
  } else if (tooMany && !isReference) {
    body = (
      <InlineEmptyState
        icon="filter"
        orientation="horizontal"
        heading="Too many servers or people in this link"
        description="Connection Logs can filter by up to 50 servers and 50 people. Remove some to see attempts."
        action={
          <Button variant="secondary" onClick={resetAll}>
            Reset filters
          </Button>
        }
      />
    );
  } else if (beforeRetention && !isReference) {
    const oldest = new Date(now.getTime() - RETENTION_MS).toISOString();
    body = (
      <InlineEmptyState
        icon="calendar"
        orientation="horizontal"
        heading="Connection Logs cover the last 30 days"
        description={`Logs are available from ${formatSince(oldest, now)}.`}
        action={
          <Button
            variant="secondary"
            onClick={() => filters.setValue("date", presetValue("30d"))}
          >
            Last 30 days
          </Button>
        }
      />
    );
  } else if (isError) {
    body = (
      <InlineEmptyState
        icon="triangle-alert"
        orientation="horizontal"
        heading="Couldn't load Connection Logs"
        description="Your MCP connections aren't affected."
        action={
          <Button
            variant="secondary"
            onClick={() =>
              isReference
                ? retryReference()
                : void (countsFailed ? counts.refetch() : list.refetch())
            }
          >
            <Button.LeftIcon>
              <RefreshCw className="size-4" />
            </Button.LeftIcon>
            <Button.Text>Try again</Button.Text>
          </Button>
        }
      />
    );
  } else if (
    (textFilters === "pending" || (isPending && !searchBlocked)) &&
    rows.length === 0
  ) {
    body = <AttemptsSkeleton label="Loading Connection Logs" />;
  } else if (textFilters === "too-broad") {
    body = (
      <InlineEmptyState
        icon="search"
        orientation="horizontal"
        heading="Too many matches"
        description={`More than ${MAX_FILTER_VALUES} people or servers match “${search}”. Type more of the name.`}
      />
    );
  } else if (rows.length === 0) {
    const widerRange = WIDER_RANGE[values.date.preset ?? "custom"];
    body = isReference ? (
      <InlineEmptyState
        icon="search"
        orientation="horizontal"
        heading="No attempt with this reference"
        description={
          serverId
            ? `Reference search covers the last 30 days of this ${serverNoun}.`
            : "Reference search covers the last 30 days of this MCP sign-in."
        }
      />
    ) : partialReference ? (
      <InlineEmptyState
        icon="search"
        orientation="horizontal"
        heading="Search needs the whole reference"
        description="Search finds an attempt by its full reference. Paste all of it from the app's error."
      />
    ) : filtersActive || search ? (
      <InlineEmptyState
        icon="search"
        orientation="horizontal"
        heading="No attempts match these filters"
        description={noMatchSentence(
          serverId ? { ...values, server: [] } : values,
          optionsById,
          search,
        )}
        action={
          <Button variant="secondary" onClick={resetAll}>
            Reset filters
          </Button>
        }
      />
    ) : (
      <InlineEmptyState
        icon="scroll-text"
        orientation="horizontal"
        heading={`No attempts in ${rangePhrase(values, optionsById)}`}
        description={`Nothing connected or failed in ${rangePhrase(values, optionsById)}.`}
        action={
          widerRange ? (
            <Button
              variant="secondary"
              onClick={() => filters.setValue("date", presetValue(widerRange))}
            >
              {chipLabel(LOG_FILTERS[0], presetValue(widerRange))}
            </Button>
          ) : undefined
        }
      />
    );
  } else {
    const hasMore = !isReference && !!list.hasNextPage;
    body = (
      <AttemptsTable
        className={
          list.isPlaceholderData && !isReference ? "opacity-60" : undefined
        }
        rows={rows}
        now={now}
        onOpen={(row) => setParam(ATTEMPT_PARAM, row.id)}
        rowActions={rowActions}
        selectedId={openReference}
        hasMore={hasMore}
        onLoadMore={loadMore}
        footer={
          isReference ? undefined : (
            <AttemptsFooter total={total} hasMore={hasMore} />
          )
        }
      />
    );
  }

  return (
    <div className="space-y-4">
      <Page.Toolbar>
        <Page.Toolbar.Row>
          <Page.Toolbar.Search
            value={search}
            onChange={(value) => setParam(SEARCH_PARAM, value || null)}
            debounceMs={250}
            placeholder={
              serverId
                ? peopleHidden
                  ? "Search reference"
                  : "Search reference or person"
                : peopleHidden
                  ? "Search reference or server"
                  : "Search reference, person or server"
            }
            className="w-full max-w-md"
          />
          {filtersActive && loggingEnabled ? (
            <Page.Toolbar.Leading>
              <Button
                variant="tertiary"
                onClick={resetAll}
                className="text-muted-foreground h-10 gap-1"
              >
                <X className="size-3.5" />
                <span className="text-eyebrow">Reset filters</span>
              </Button>
            </Page.Toolbar.Leading>
          ) : null}
          {countText || serverId ? (
            <Page.Toolbar.Actions>
              <span className="text-muted-foreground flex items-center gap-2 text-sm whitespace-nowrap">
                {countText}
                {countText && serverId ? <span aria-hidden>·</span> : null}
                {serverId ? (
                  <Link
                    to={`${routes.mcpSessions.provider.connectionLogs.href(providerId)}?${withServer(searchParams, serverId)}`}
                    className="text-foreground inline-flex items-center gap-1 hover:underline"
                  >
                    Open in MCP Sign-in with this {serverNoun}
                    <ArrowRight className="size-3.5" aria-hidden />
                  </Link>
                ) : null}
              </span>
            </Page.Toolbar.Actions>
          ) : null}
          <Page.Toolbar.Refresh onRefresh={refresh} isRefreshing={isFetching} />
        </Page.Toolbar.Row>
        {loggingEnabled ? (
          <Page.Toolbar.Row>
            <Page.Toolbar.Filters
              schema={schema}
              showSheetCount={false}
              showClearAll={false}
              values={chipValues}
              optionsById={optionsById}
              onChange={setFilter}
              onClear={(id) =>
                id === "app"
                  ? setFilter(id, null)
                  : filters.clearValue(id as keyof LogFilterValues)
              }
              onClearAll={filters.clearAll}
              renderSheet={(sheet) => (
                <LogFilterSheet
                  {...sheet}
                  schema={schema}
                  values={values}
                  optionsById={optionsById}
                  facets={
                    beforeRetention
                      ? undefined
                      : searching
                        ? searchedCounts.isPlaceholderData
                          ? undefined
                          : searchedCounts.data?.facets
                        : textFilters
                          ? undefined
                          : filteredFacets
                  }
                  total={beforeRetention || isReference ? undefined : total}
                  onChange={setFilter}
                  onReset={resetAll}
                />
              )}
            />
          </Page.Toolbar.Row>
        ) : null}
      </Page.Toolbar>
      {isReference ? (
        <p className="text-muted-foreground -mt-2 text-xs">
          Reference search covers all 30 days.
        </p>
      ) : null}
      {viewerScope === "own" ? <OwnAttemptsNotice /> : null}
      {peopleHidden && !peopleNoticeAbove ? <PeopleHiddenNotice /> : null}

      {body}

      <AttemptDetailSheet
        reference={openReference}
        providerId={providerId}
        lockedServerId={serverId}
        serverNoun={serverNoun}
        providerName={providers.find((p) => p.id === providerId)?.slug}
        inConnectionLogs
        onClose={() => setParam(ATTEMPT_PARAM, null)}
      />
    </div>
  );
}

function noMatchSentence(
  values: LogFilterValues,
  options: OptionsById,
  search: string,
): string {
  const range = rangePhrase(values, options);
  if (search) return `Nothing matches “${search}” in ${range}.`;
  const others =
    [values.service, values.app, values.appVersion, values.network].some(
      Boolean,
    ) ||
    values.person.length > 0 ||
    values.step.length > 0 ||
    values.message.length > 0;
  if (others) return `No attempts match these filters in ${range}.`;
  const verb =
    values.outcome.length === 1 ? OUTCOME_SENTENCE[values.outcome[0]!] : null;
  const only = values.server.length === 1 ? values.server[0] : undefined;
  const server = only
    ? options.server?.find((o) => "value" in o && o.value === only)
    : undefined;
  const on = server && "label" in server ? ` on ${server.label as string}` : "";
  return verb
    ? `Nothing ${verb}${on} in ${range}.`
    : `No attempt matches${on} in ${range}.`;
}

/** Turns logging on for an organization admin; others are told who can. */
function EnableLoggingAction(): JSX.Element {
  const organization = useOrganization();
  const isCurrentOrganization = useIsCurrentOrganization(organization.id);
  const queryClient = useQueryClient();
  const enable = useFeaturesSetMutation({
    onSuccess: () => {
      if (!isCurrentOrganization()) return;
      void queryClient.invalidateQueries({
        queryKey: [CONNECTION_HEALTH_QUERY_ROOT],
      });
    },
    onError: () => {
      if (isCurrentOrganization())
        toast.error("Couldn't turn on logging. Try again.");
    },
  });
  return (
    <div className="flex flex-col items-center gap-2">
      <RequireScope
        scope="org:admin"
        level="section"
        fallback={
          <p className="text-muted-foreground text-sm">
            An organization admin can turn it on.
          </p>
        }
      >
        <Button
          disabled={enable.isPending}
          onClick={() =>
            enable.mutate({
              request: {
                setProductFeatureRequestBody: {
                  organizationId: organization.id,
                  featureName: FeatureName.Logs,
                  enabled: true,
                },
              },
            })
          }
        >
          {enable.isPending ? "Enabling..." : "Enable logging"}
        </Button>
      </RequireScope>
    </div>
  );
}

/** Said once wherever the API reads only the viewer's own attempts. */
export function OwnAttemptsNotice(): JSX.Element {
  return (
    <p className="text-muted-foreground text-sm">
      You see only your own connection attempts. To see everyone&apos;s, ask an
      admin for Manage MCP servers on this project.
    </p>
  );
}
