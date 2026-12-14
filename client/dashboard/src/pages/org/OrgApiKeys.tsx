import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import {
  defineFilters,
  useFilterState,
  type FilterValue,
} from "@/components/filters";
import { ResourceListPage } from "@/components/page-templates";
import { BulkActionBar } from "@/components/ui/bulk-action-bar";
import { Checkbox } from "@/components/ui/Checkbox";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { Text } from "@/components/ui/Text";
import { HumanizeDateTime } from "@/lib/dates";
import { handleError } from "@/lib/errors";
import type { Key } from "@gram/client/models/components/key.js";
import { LastUsed, Scope } from "@gram/client/models/operations/listapikeys.js";
import { invalidateAllListAPIKeys } from "@gram/client/react-query/listAPIKeys";
import { Button } from "@/components/ui/Button";
import { Icon } from "@/components/ui/Icon";
import { Spinner } from "@/components/ui/Spinner";
import type { Column, SortDescriptor } from "@/components/ui/Table";
import { Table } from "@/components/ui/Table";
import { sortTableData } from "@/components/ui/Table/sorting";
import { useRowSelection } from "@/hooks/useRowSelection";
import {
  keepPreviousData,
  useInfiniteQuery,
  useMutation,
  useQueryClient,
} from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useOrganization } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { cn } from "@/lib/utils";
import { RequireScope } from "@/components/require-scope";
import { CreateApiKeySheet } from "./CreateApiKeySheet";
import {
  ORGANIZATION_WIDE,
  projectBindingLabel,
} from "./api-key-project-binding";
import { KeyPolicySheet } from "./KeyPolicySheet";
import { keyPolicySummary } from "./key-policy";

// Large organizations hold thousands of keys, most of them minted by plugins,
// so the page reads one page at a time and searches on the server.
const API_KEYS_PAGE_SIZE = 50;
const SEARCH_DEBOUNCE_MS = 300;

// The order the server returns, so the first paint is already sorted by the
// column the header marks.
const DEFAULT_SORT: SortDescriptor = { id: "createdAt", direction: "desc" };

// The selection column holds one checkbox between the table's cell padding.
const SELECT_COLUMN_WIDTH_PX = 48;
// The bulk bar covers the header row's labels, which is this tall.
const HEADER_ROW_HEIGHT_PX = 41;

// There is no bulk revoke endpoint, so a bulk revoke is one request per key,
// a few at a time.
const REVOKE_CONCURRENCY = 5;

// The server applies these, like the search, so they cover every key in the
// organization and not only the pages loaded so far.
const API_KEY_FILTERS = defineFilters([
  {
    id: "project",
    label: "Project binding",
    kind: "select",
    pinned: true,
    allLabel: "Any project binding",
    chipPrefix: true,
  },
  {
    id: "scope",
    label: "Scope",
    kind: "select",
    pinned: true,
    allLabel: "Any scope",
    chipPrefix: true,
  },
  {
    id: "last_used",
    label: "Last used",
    kind: "select",
    pinned: true,
    allLabel: "Used any time",
  },
]);

const SCOPE_OPTIONS: { label: string; value: Scope }[] = [
  { label: "Consumer", value: Scope.Consumer },
  { label: "Producer", value: Scope.Producer },
  { label: "Chat", value: Scope.Chat },
  { label: "Hooks", value: Scope.Hooks },
  // Device credentials carry these and are listed with the other keys.
  { label: "Agent", value: Scope.Agent },
  { label: "Agent user", value: Scope.AgentUser },
];

const LAST_USED_OPTIONS: { label: string; value: LastUsed }[] = [
  { label: "Never used", value: LastUsed.Never },
  { label: "Used in the last 30 days", value: LastUsed.Within30Days },
  { label: "Not used for 30 days", value: LastUsed.Over30Days },
  { label: "Not used for 90 days", value: LastUsed.Over90Days },
];

// What keys.list is asked for besides the page. A filter value comes from the
// URL, so anything that is not one of the offered options is dropped rather
// than sent.
type KeyListFilters = {
  search?: string;
  projectId?: string;
  organizationWide?: boolean;
  scope?: Scope;
  lastUsed?: LastUsed;
};

function keyId(key: Key): string {
  return key.id;
}

// Starts with the SDK's keys.list prefix, so every invalidateAllListAPIKeys
// call (create, revoke, policy edits, plugin rotations) also refreshes this
// list. "infinite" keeps it apart from the SDK's single-page cache entries,
// which hold a different data shape. The organization is part of the key so
// switching organizations never shows the previous one's cached pages.
function orgApiKeysQueryKey(organizationId: string, filters: KeyListFilters) {
  return [
    "@gram/client",
    "keys",
    "list",
    "infinite",
    { organizationId, limit: API_KEYS_PAGE_SIZE, ...filters },
  ] as const;
}

export default function OrgApiKeys(): JSX.Element {
  const organization = useOrganization();
  // The key fetching request returns a forbidden error without the org:admin
  // scope; the outer RequireScope gates rendering (and the data hook) on that
  // scope.
  return (
    <RequireScope scope="org:admin" level="page">
      <OrgApiKeysInner key={organization.id} />
    </RequireScope>
  );
}

function OrgApiKeysInner() {
  const organization = useOrganization();
  const projectLabel = (id?: string) =>
    projectBindingLabel(organization.projects, id);
  const [isCreateSheetOpen, setIsCreateSheetOpen] = useState(false);
  const [keysToRevoke, setKeysToRevoke] = useState<Key[] | null>(null);
  const [sort, setSort] = useState<SortDescriptor | null>(DEFAULT_SORT);
  const isSupportSession = useIsSupportSession();
  const [keyForPolicy, setKeyForPolicy] = useState<Key | null>(null);
  const queryClient = useQueryClient();
  const sdk = useSdkClient();
  const [apiKeySearch, setApiKeySearch] = useState("");
  const search = apiKeySearch.trim();
  const {
    values: filterValues,
    setValue: setFilter,
    clearValue: clearFilter,
    clearAll: clearAllFilters,
  } = useFilterState(API_KEY_FILTERS);

  // A filter value comes from the URL, so it can name a project that is gone
  // or an option that was never offered. Those are dropped here, and both the
  // request and the chips read these applied values: the toolbar never shows
  // a filter as active that the list is not using.
  const appliedScope =
    SCOPE_OPTIONS.find((option) => option.value === filterValues.scope)
      ?.value ?? null;
  const appliedLastUsed =
    LAST_USED_OPTIONS.find((option) => option.value === filterValues.last_used)
      ?.value ?? null;
  const appliedProject =
    filterValues.project === ORGANIZATION_WIDE ||
    organization.projects.some((project) => project.id === filterValues.project)
      ? filterValues.project
      : null;
  const appliedFilterValues = {
    project: appliedProject,
    scope: appliedScope,
    last_used: appliedLastUsed,
  };
  const listFilters: KeyListFilters = {
    search: search === "" ? undefined : search,
    organizationWide: appliedProject === ORGANIZATION_WIDE ? true : undefined,
    projectId:
      appliedProject !== null && appliedProject !== ORGANIZATION_WIDE
        ? appliedProject
        : undefined,
    scope: appliedScope ?? undefined,
    lastUsed: appliedLastUsed ?? undefined,
  };
  const isFiltered = Object.values(listFilters).some(
    (value) => value !== undefined,
  );

  const keysQuery = useInfiniteQuery({
    queryKey: orgApiKeysQueryKey(organization.id, listFilters),
    queryFn: ({ pageParam, signal }) =>
      sdk.keys.list(
        {
          limit: API_KEYS_PAGE_SIZE,
          cursor: pageParam,
          ...listFilters,
        },
        undefined,
        { fetchOptions: { signal } },
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (lastPage) => lastPage.nextCursor,
    // Keep the current rows on screen while a new search or filter loads, so
    // the toolbar (and the search box being typed in) never unmounts.
    placeholderData: keepPreviousData,
  });

  const keys = useMemo(
    () => keysQuery.data?.pages.flatMap((page) => page.keys) ?? [],
    [keysQuery.data],
  );

  const selection = useRowSelection(keys, keyId);
  // While a new search or filter loads, the rows on screen still belong to
  // the previous one. They stay visible but cannot be selected or revoked, so
  // nothing is revoked from a list the toolbar no longer describes.
  const showsPreviousResults = keysQuery.isPlaceholderData;

  // Revokes every key it is given and reports the ones that failed, so a
  // partial failure leaves exactly those keys in the dialog to retry. The
  // first failure's reason is kept: a refusal (a missing permission, a key
  // that is already gone) is shown the way any other failed request is.
  const revokeKeysMutation = useMutation({
    mutationFn: async (targets: Key[]) => {
      const failed: Key[] = [];
      let reason: unknown;
      for (let i = 0; i < targets.length; i += REVOKE_CONCURRENCY) {
        const batch = targets.slice(i, i + REVOKE_CONCURRENCY);
        const results = await Promise.allSettled(
          batch.map((key) => sdk.keys.revokeById({ id: key.id })),
        );
        results.forEach((result, index) => {
          const key = batch[index];
          if (result.status !== "rejected" || !key) return;
          if (failed.length === 0) reason = result.reason;
          failed.push(key);
        });
      }
      return { failed, reason, total: targets.length };
    },
    onSuccess: async ({ failed, reason }) => {
      setKeysToRevoke(failed.length > 0 ? failed : null);
      if (failed.length > 0) handleError(reason, { title: "Couldn't revoke" });
      await invalidateAllListAPIKeys(queryClient);
    },
  });

  const closeRevokeDialog = () => {
    setKeysToRevoke(null);
    revokeKeysMutation.reset();
  };

  const revokeFailure = revokeKeysMutation.data?.failed.length
    ? revokeKeysMutation.data
    : null;

  const apiKeyColumns: Column<Key>[] = [
    {
      key: "select",
      header: (
        <Checkbox
          checked={selection.allState}
          onCheckedChange={() => selection.toggleAll()}
          disabled={showsPreviousResults}
          aria-label="Select all loaded keys"
        />
      ),
      width: `${SELECT_COLUMN_WIDTH_PX}px`,
      render: (key: Key) => (
        <Checkbox
          checked={selection.isSelected(key.id)}
          onCheckedChange={() => selection.toggle(key.id)}
          disabled={showsPreviousResults}
          aria-label={`Select ${key.name}`}
        />
      ),
    },
    {
      key: "name",
      header: "Name",
      width: "2fr",
      sortable: true,
      sortValue: (key: Key) => key.name,
      render: (key: Key) => <Text variant="body">{key.name}</Text>,
    },
    {
      key: "key",
      header: "Key",
      width: "1fr",
      render: (key: Key) => <Text variant="body">{key.keyPrefix}</Text>,
    },
    {
      key: "scopes",
      header: "Scopes",
      width: "1fr",
      render: (key: Key) => <Text variant="body">{key.scopes.join(", ")}</Text>,
    },
    {
      key: "projectId",
      header: "Project binding",
      width: "1fr",
      sortable: true,
      sortValue: (key: Key) => projectLabel(key.projectId),
      render: (key: Key) => (
        <Text variant="body">{projectLabel(key.projectId)}</Text>
      ),
    },
    {
      key: "policyGrants",
      header: "MCP access",
      width: "1fr",
      render: (key: Key) =>
        key.subjectUrn ? (
          <Text variant="body" className="text-muted-foreground">
            Set by its agent
          </Text>
        ) : isSupportSession ? (
          <Text variant="body">{keyPolicySummary(key)}</Text>
        ) : (
          <Button
            variant="tertiary"
            size="sm"
            onClick={() => setKeyForPolicy(key)}
            className="h-auto px-0 py-0 font-sans normal-case tracking-normal underline decoration-dotted underline-offset-4 hover:bg-transparent hover:decoration-solid"
          >
            <Button.Text className="font-sans normal-case tracking-normal">
              {keyPolicySummary(key)}
            </Button.Text>
          </Button>
        ),
    },
    {
      key: "createdAt",
      header: "Created",
      width: "1fr",
      sortable: true,
      sortValue: (key: Key) => key.createdAt,
      render: (key: Key) => <HumanizeDateTime date={key.createdAt} />,
    },
    {
      key: "lastAccessedAt",
      header: "Last used",
      width: "1fr",
      sortable: true,
      // Never-used keys have no value, which the table sorts last.
      sortValue: (key: Key) => key.lastAccessedAt,
      render: (key: Key) =>
        key.lastAccessedAt ? (
          <HumanizeDateTime date={key.lastAccessedAt} />
        ) : (
          <Text variant="body" className="text-muted-foreground">
            Never
          </Text>
        ),
    },
    {
      key: "actions",
      header: "",
      width: "80px",
      render: (key: Key) => (
        <Button
          variant="tertiary"
          size="sm"
          onClick={() => setKeysToRevoke([key])}
          disabled={showsPreviousResults}
          aria-description={key.name}
          className="hover:text-destructive"
        >
          <Button.LeftIcon>
            <Icon name="trash-2" className="h-4 w-4" />
          </Button.LeftIcon>
          {/* The end-to-end key flow finds this button, the dialog and its
              confirm button by their exact names, so those stay as they were.
              The key's name is the button's description instead, so a screen
              reader moving between buttons still hears which key it is. */}
          <Button.Text className="sr-only">Revoke API key</Button.Text>
        </Button>
      ),
    },
  ];

  const sortedKeys = sortTableData(keys, apiKeyColumns, sort) as Key[];
  const isDefaultSort =
    sort?.id === DEFAULT_SORT.id && sort.direction === DEFAULT_SORT.direction;

  const newApiKeyButton = (
    <RequireScope scope="org:admin" level="component">
      <Button onClick={() => setIsCreateSheetOpen(true)}>New API Key</Button>
    </RequireScope>
  );

  const createKeyButton = (
    <RequireScope scope="org:admin" level="component">
      <Button
        size="sm"
        variant="secondary"
        onClick={() => setIsCreateSheetOpen(true)}
      >
        <Button.LeftIcon>
          <Icon name="key-round" className="h-4 w-4" />
        </Button.LeftIcon>
        <Button.Text>Create Key</Button.Text>
      </Button>
    </RequireScope>
  );

  // Only an unfiltered empty list means the organization has no keys. An
  // empty search or filter result keeps the toolbar so it can be changed. A
  // failed read is not an empty organization: the client suppresses 401 and
  // 403 errors, so they land here and get their own message below.
  const hasNoKeys =
    !keysQuery.isPending &&
    !keysQuery.isError &&
    !isFiltered &&
    keys.length === 0;

  return (
    <>
      <ResourceListPage
        title="API Keys"
        description="Create and manage API keys to authenticate programmatic access to platform services, including MCP service deployments, tool management, and other connections."
        primaryAction={newApiKeyButton}
        search={{
          value: apiKeySearch,
          onChange: setApiKeySearch,
          placeholder: "Search by key name",
          debounceMs: SEARCH_DEBOUNCE_MS,
        }}
        filters={{
          schema: API_KEY_FILTERS,
          values: appliedFilterValues,
          optionsById: {
            project: [
              { label: "Organization-wide", value: ORGANIZATION_WIDE },
              ...organization.projects.map((project) => ({
                label: project.name,
                value: project.id,
              })),
            ],
            scope: SCOPE_OPTIONS,
            last_used: LAST_USED_OPTIONS,
          },
          onChange: setFilter as (id: string, value: FilterValue) => void,
          onClear: clearFilter as (id: string) => void,
          onClearAll: clearAllFilters,
        }}
        isLoading={keysQuery.isPending}
        isEmpty={hasNoKeys}
        empty={{
          icon: "key-round",
          heading: "No API keys yet",
          action: createKeyButton,
        }}
      >
        {keys.length > 0 ? (
          <div
            className={cn(
              "relative transition-opacity",
              showsPreviousResults && "opacity-60",
            )}
            aria-busy={showsPreviousResults}
          >
            <BulkActionBar
              selectedCount={selection.selectedCount}
              actions={[
                {
                  label:
                    selection.selectedCount === 1
                      ? "Revoke key"
                      : `Revoke ${selection.selectedCount} keys`,
                  disabled: showsPreviousResults,
                  // In the order the table shows them, so the dialog's list
                  // reads the same way as the rows just checked.
                  onClick: () =>
                    setKeysToRevoke(
                      sortedKeys.filter((key) => selection.isSelected(key.id)),
                    ),
                },
              ]}
              leftOffsetPx={SELECT_COLUMN_WIDTH_PX - 16}
              heightPx={HEADER_ROW_HEIGHT_PX}
            />
            <Table
              columns={apiKeyColumns}
              data={sortedKeys}
              rowKey={(row) => row.id}
              sort={sort}
              onSortChange={setSort}
              // The header stays put while the rows scroll, so the sort
              // controls and the bulk bar over them never leave the view.
              className="max-h-[500px] overflow-y-auto [&>thead]:sticky [&>thead]:top-0 [&>thead]:z-10 [&>thead]:bg-card"
            />
            <ApiKeysFooter
              count={keys.length}
              sortCoversLoadedKeysOnly={keysQuery.hasNextPage && !isDefaultSort}
              hasNextPage={keysQuery.hasNextPage}
              isFetchingNextPage={keysQuery.isFetchingNextPage}
              onLoadMore={() => {
                void keysQuery.fetchNextPage();
              }}
            />
          </div>
        ) : keysQuery.isError ? (
          <div
            role="alert"
            className="border-border bg-background flex min-h-32 flex-col items-center justify-center gap-4 border p-6"
          >
            <Text variant="body">Couldn&apos;t load API keys</Text>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => {
                void keysQuery.refetch();
              }}
            >
              Try again
            </Button>
          </div>
        ) : (
          <div
            role="status"
            className="border-border bg-background flex min-h-32 flex-col items-center justify-center gap-4 border p-6"
          >
            <Text variant="body">No matching API keys</Text>
          </div>
        )}
      </ResourceListPage>

      <CreateApiKeySheet
        open={isCreateSheetOpen}
        onOpenChange={setIsCreateSheetOpen}
      />

      {keyForPolicy ? (
        <KeyPolicySheet
          key={keyForPolicy.id}
          apiKey={keyForPolicy}
          onOpenChange={(open) => {
            if (!open) setKeyForPolicy(null);
          }}
        />
      ) : null}

      <RevokeKeysDialog
        keys={keysToRevoke}
        isPending={revokeKeysMutation.isPending}
        error={
          revokeKeysMutation.isError
            ? "Couldn't revoke. Try again."
            : revokeFailure
              ? revokeFailureMessage(revokeFailure)
              : undefined
        }
        onConfirm={() => {
          if (keysToRevoke) revokeKeysMutation.mutate(keysToRevoke);
        }}
        onClose={closeRevokeDialog}
      />
    </>
  );
}

// A failed request does not say whether the key was revoked: the server may
// have done it and the response been lost. So this says what could not be
// confirmed, not that the keys are still active.
function revokeFailureMessage({
  failed,
  total,
}: {
  failed: Key[];
  total: number;
}): string {
  if (total === 1) return "Couldn't confirm this key was revoked. Try again.";
  const revoked = total - failed.length;
  return `Revoked ${revoked} of ${total} keys. Couldn't confirm the keys listed here were revoked. Try again.`;
}

function RevokeKeysDialog({
  keys,
  isPending,
  error,
  onConfirm,
  onClose,
}: {
  keys: Key[] | null;
  isPending: boolean;
  error?: string;
  onConfirm: () => void;
  onClose: () => void;
}) {
  const count = keys?.length ?? 0;
  const single = count === 1 ? keys?.[0] : undefined;
  return (
    <ConfirmDialog
      open={count > 0}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      title={single ? "Revoke API Key" : `Revoke ${count} API keys`}
      description={
        single ? (
          <>
            <span className="text-foreground font-medium">{single.name}</span>{" "}
            stops working immediately, and anything still using it will fail to
            authenticate. This can&apos;t be undone.
          </>
        ) : (
          "These keys stop working immediately, and anything still using them will fail to authenticate. This can't be undone."
        )
      }
      confirmLabel={single ? "Revoke Key" : `Revoke ${count} keys`}
      pendingLabel="Revoking…"
      onConfirm={onConfirm}
      isPending={isPending}
      error={error}
    >
      {single ? null : (
        <ul
          aria-label="Keys to revoke"
          className="max-h-48 list-disc overflow-y-auto border py-2 pr-3 pl-8"
        >
          {keys?.map((key) => (
            <li key={key.id}>
              <Text small>{key.name}</Text>
            </li>
          ))}
        </ul>
      )}
    </ConfirmDialog>
  );
}

function ApiKeysFooter({
  count,
  sortCoversLoadedKeysOnly,
  hasNextPage,
  isFetchingNextPage,
  onLoadMore,
}: {
  count: number;
  // Sorting reorders the keys already loaded; it cannot see the ones the
  // server has not sent yet.
  sortCoversLoadedKeysOnly: boolean;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  onLoadMore: () => void;
}) {
  return (
    <div className="flex items-center justify-between border-x border-b px-4 py-3">
      <Text muted small>
        {count.toLocaleString()} {count === 1 ? "key" : "keys"} shown
        {sortCoversLoadedKeysOnly
          ? ". Sorting covers these keys only; load more to include the rest."
          : null}
      </Text>
      {hasNextPage ? (
        <Button
          variant="secondary"
          size="sm"
          onClick={onLoadMore}
          disabled={isFetchingNextPage}
        >
          {isFetchingNextPage ? (
            <>
              <Spinner className="mr-0 size-4" />
              Loading...
            </>
          ) : (
            "Load more"
          )}
        </Button>
      ) : null}
    </div>
  );
}
