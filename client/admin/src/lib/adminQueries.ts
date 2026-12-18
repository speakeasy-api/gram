// One queryOptions export per admin endpoint.
//
// Every read and every invalidation goes through these, so a cache key is
// written once. A key spelled out at a call site is the usual cause of a
// mutation that updates the server and leaves the table showing the old row.

import {
  queryOptions,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";
import {
  getChatTranscriptBackfill,
  getHooksReleaseProgress,
  getHooksRollout,
  getOrganization,
  getOrganizationChatAnalysisSettings,
  getOrganizationHooksRollout,
  getOrganizationStats,
  getInferenceSpendHistory,
  getPaygBillingSummary,
  getStripeSubscription,
  getProject,
  getSession,
  listChatTranscriptCompletion,
  listChatTranscriptOrganizations,
  listChatTranscriptProjects,
  listOrganizationMembers,
  listOrganizationProjects,
  listOrganizationAssistants,
  listAssistantMigrationOrganizations,
  listOrganizations,
  listUsers,
  listUserOrganizations,
  listProjectMcpServers,
  omitUnset,
  type AdminInferenceSpendMonth,
  type AdminOrganization,
  type AdminOrganizationChatAnalysisSettings,
  type AdminOrganizationHooksRollout,
  type AdminProjectDetail,
  type ChatTranscriptCompletion,
  type ChatTranscriptProject,
  type AdminPaygBillingSummary,
  type AdminStripeSubscription,
  type ListOrganizationMembersResult,
  type ListOrganizationProjectsResult,
  type AdminOrganizationAssistants,
  type ListOrganizationsParams,
  type ListOrganizationsResult,
  type ListProjectMcpServersResult,
} from "@/lib/gramAdminApi";
import { queryKeyAdminListOrganizationActivityInfinite } from "@gram/admin-client/react-query/adminListOrganizationActivity.core";
import { buildAdminListCustomDomainsQuery } from "@gram/admin-client/react-query/adminListCustomDomains.core";
import type { AdminListCustomDomainsRequest } from "@gram/admin-client/models/operations/adminlistcustomdomains";
import { buildAdminListAIProductsQuery } from "@gram/admin-client/react-query/adminListAIProducts.core";
import { buildAdminGetAIProductQuery } from "@gram/admin-client/react-query/adminGetAIProduct.core";
import type { AdminListAIProductsRequest } from "@gram/admin-client/models/operations/adminlistaiproducts";
import { buildAdminListCIMDClientCandidatesQuery } from "@gram/admin-client/react-query/adminListCIMDClientCandidates.core";
import { buildAdminGetCIMDClientCandidateQuery } from "@gram/admin-client/react-query/adminGetCIMDClientCandidate.core";
import type { AdminListCIMDClientCandidatesRequest } from "@gram/admin-client/models/operations/adminlistcimdclientcandidates";
import { cimdCandidateName } from "@/lib/cimdCandidateName";
import { adminListPluginRepositoryMigrations } from "@gram/admin-client/funcs/adminListPluginRepositoryMigrations";
import type { AdminListPluginRepositoryMigrationsRequest } from "@gram/admin-client/models/operations/adminlistpluginrepositorymigrations";
import type { AdminPluginRepositoryMigrationList } from "@gram/admin-client/models/components/adminpluginrepositorymigrationlist";
import { unwrapAsync } from "@gram/admin-client/types/fp";
import { redirecting, redirectingClient } from "@/lib/adminSdkClient";

// What queryOptions infers, named so the exports can carry the return type that
// `typescript/explicit-module-boundary-types` demands. Writing the shape out by
// hand instead would drop the tag queryOptions puts on queryKey, and that tag
// is what tells setQueryData which payload the key holds.
//
// TKey has to be the exact tuple. Collapsing it to QueryKey fails to compile,
// because `enabled` takes a Query<..., TKey> and that position is
// contravariant. The `as const` on each key exists to produce that tuple.
type AdminQuery<TData, TKey extends QueryKey> = ReturnType<
  typeof queryOptions<TData, Error, TData, TKey>
>;

// The backend ends the session, never the client, so staleTime keeps a good
// session from refetching. A failed check holds no data, which React Query
// always treats as stale, so it still retries on focus and on reconnect.
export const adminSessionQuery = queryOptions({
  queryKey: ["adminSession"] as const,
  queryFn: getSession,
  staleTime: Infinity,
});

// Call with no argument for the key that covers every filter and every page:
// invalidateQueries({ queryKey: organizationsListQuery().queryKey }).
export function organizationsListQuery(
  params: ListOrganizationsParams = {},
): AdminQuery<
  ListOrganizationsResult,
  readonly ["gram-admin-organizations", ListOrganizationsParams]
> {
  return queryOptions({
    queryKey: ["gram-admin-organizations", omitUnset(params)] as const,
    queryFn: () => listOrganizations(params),
  });
}

// A constant, not a function: with no parameters there is no key to move, so
// filtering the table cannot make these totals track the rows on screen.
export const organizationsStatsQuery = queryOptions({
  queryKey: ["gram-admin-organization-stats"] as const,
  queryFn: getOrganizationStats,
});

// Named once, because the detail entry is reached two ways. The route takes an
// id or a slug and each is its own entry, so this is the only thing the two
// have in common and the only way to name both at once.
const ORGANIZATION_KEY = "gram-admin-organization";

export function organizationQuery(
  idOrSlug: string,
): AdminQuery<AdminOrganization, readonly ["gram-admin-organization", string]> {
  return queryOptions({
    queryKey: [ORGANIZATION_KEY, idOrSlug] as const,
    queryFn: () => getOrganization(idOrSlug),
  });
}

export function invalidateOrganizationActivity(
  qc: QueryClient,
  organizationID: string,
): void {
  void qc.invalidateQueries({
    queryKey: queryKeyAdminListOrganizationActivityInfinite({
      organizationId: organizationID,
    }),
    exact: true,
  });
}

export function organizationChatAnalysisSettingsQuery(
  organizationID: string,
): AdminQuery<
  AdminOrganizationChatAnalysisSettings,
  readonly ["gram-admin-organization-chat-analysis-settings", string]
> {
  return queryOptions({
    queryKey: [
      "gram-admin-organization-chat-analysis-settings",
      organizationID,
    ] as const,
    queryFn: () => getOrganizationChatAnalysisSettings(organizationID),
  });
}

// The platform-wide state, and every organization's state, change together
// when the default pin moves, so a write invalidates both prefixes.
export const hooksRolloutQuery = queryOptions({
  queryKey: ["gram-admin-hooks-rollout"] as const,
  queryFn: getHooksRollout,
});

export const hooksReleaseProgressQuery = queryOptions({
  queryKey: ["gram-admin-hooks-release-progress"] as const,
  queryFn: getHooksReleaseProgress,
});

const ORGANIZATION_HOOKS_ROLLOUT_KEY = "gram-admin-organization-hooks-rollout";

export function organizationHooksRolloutQuery(
  organizationID: string,
): AdminQuery<
  AdminOrganizationHooksRollout,
  readonly ["gram-admin-organization-hooks-rollout", string]
> {
  return queryOptions({
    queryKey: [ORGANIZATION_HOOKS_ROLLOUT_KEY, organizationID] as const,
    queryFn: () => getOrganizationHooksRollout(organizationID),
  });
}

export function invalidateHooksRollout(qc: QueryClient): void {
  void qc.invalidateQueries({ queryKey: hooksRolloutQuery.queryKey });
  void qc.invalidateQueries({ queryKey: [ORGANIZATION_HOOKS_ROLLOUT_KEY] });
  void qc.invalidateQueries({ queryKey: hooksReleaseProgressQuery.queryKey });
}

export function organizationProjectsQuery(
  organizationID: string,
): AdminQuery<
  ListOrganizationProjectsResult,
  readonly ["gram-admin-organization-projects", string]
> {
  return queryOptions({
    queryKey: ["gram-admin-organization-projects", organizationID] as const,
    queryFn: () => listOrganizationProjects(organizationID),
  });
}

export function organizationAssistantsQuery(
  organizationID: string,
): AdminQuery<
  AdminOrganizationAssistants,
  readonly ["gram-admin-organization-assistants", string]
> {
  return queryOptions({
    queryKey: ["gram-admin-organization-assistants", organizationID] as const,
    queryFn: () => listOrganizationAssistants(organizationID),
  });
}

export function projectMcpServersQuery(
  organizationID: string,
  projectID: string,
): AdminQuery<
  ListProjectMcpServersResult,
  readonly ["gram-admin-project-mcp-servers", string, string]
> {
  return queryOptions({
    queryKey: [
      "gram-admin-project-mcp-servers",
      organizationID,
      projectID,
    ] as const,
    queryFn: () => listProjectMcpServers(organizationID, projectID),
  });
}

export function organizationMembersQuery(
  organizationID: string,
): AdminQuery<
  ListOrganizationMembersResult,
  readonly ["gram-admin-organization-members", string]
> {
  return queryOptions({
    queryKey: ["gram-admin-organization-members", organizationID] as const,
    queryFn: () => listOrganizationMembers(organizationID),
  });
}

export function inferenceSpendHistoryQuery(
  organizationID: string,
): AdminQuery<
  AdminInferenceSpendMonth[],
  readonly ["gram-admin-inference-spend-history", string]
> {
  return queryOptions({
    queryKey: ["gram-admin-inference-spend-history", organizationID] as const,
    queryFn: () => getInferenceSpendHistory(organizationID),
    retry: false,
  });
}

export function paygBillingSummaryQuery(
  organizationID: string,
): AdminQuery<
  AdminPaygBillingSummary,
  readonly ["gram-admin-payg-billing-summary", string]
> {
  return queryOptions({
    queryKey: ["gram-admin-payg-billing-summary", organizationID] as const,
    queryFn: () => getPaygBillingSummary(organizationID),
    retry: false,
  });
}

export function stripeSubscriptionQuery(
  organizationID: string,
): AdminQuery<
  AdminStripeSubscription,
  readonly ["gram-admin-stripe-subscription", string]
> {
  return queryOptions({
    queryKey: ["gram-admin-stripe-subscription", organizationID] as const,
    queryFn: () => getStripeSubscription(organizationID),
    retry: false,
  });
}

export function invalidateOrganizationBilling(
  qc: QueryClient,
  organizationID: string,
): Promise<void> {
  return Promise.all([
    qc.invalidateQueries({
      queryKey: paygBillingSummaryQuery(organizationID).queryKey,
    }),
    qc.invalidateQueries({
      queryKey: stripeSubscriptionQuery(organizationID).queryKey,
    }),
  ]).then(() => undefined);
}

// Every cache a write to an organization can stale, listed once. Cancelling and
// invalidating read the same list, so a key added here reaches both: a key added
// to one of them alone is the stale row this file exists to prevent.
const ORGANIZATION_CACHES: readonly QueryKey[] = [
  organizationsListQuery().queryKey,
  // The whole detail key rather than one organization's, and that is the point
  // rather than laziness. `writeOrganizationToCache` writes the record under its
  // id and under its slug, the row links by slug wherever there is one, and the
  // slug is not known at the moment a write goes out: it arrives with the
  // response the write has not made yet. Naming the id alone would leave the
  // entry the operator actually opened free to answer late and put the record
  // back.
  //
  // Touching another organization's detail entry costs that page a refetch and
  // nothing else, and only one detail query is ever in flight from here.
  [ORGANIZATION_KEY],
  // Measured: an invalidation cannot refire a stats fetch that is already
  // running. React Query joins the open request instead of starting a second
  // one, and its pre-write answer clears the invalidated flag as it lands. So
  // the cancel has to come first, and `invalidateOrganizationStats` covers the
  // write paths that end without one.
  organizationsStatsQuery.queryKey,
];

// Called before a write goes out, because a read already in flight outlives it.
// React Query commits whatever a request answers whenever it lands, so a list
// fetch that started before the write returns the row in its old state
// afterwards and undoes what the write just put in the cache. The row then
// reads as though the write never happened, until something fetches that page
// again.
//
// That window is ordinary rather than exotic: the list query sets no staleTime,
// so returning to the tab starts a refetch, and the operator's next press lands
// while it is still open.
//
// Cancelling rather than awaiting, because the answer is already stale: it was
// asked before the write the operator just made.
export function cancelOrganizationFetches(qc: QueryClient): Promise<void> {
  return Promise.all(
    ORGANIZATION_CACHES.map((queryKey) => qc.cancelQueries({ queryKey })),
  ).then(() => undefined);
}

// Every admin write answers with the organization in its new state, so paged
// list caches are written from the response. Refetching a filtered list can
// move the row out from under the operator who just acted on it; the detail
// cache is separately invalidated after this immediate repaint.
//
// One consequence, accepted rather than overlooked: a status-changing write
// keeps its row on a status-filtered page until something else fetches that
// page, even when the filter no longer describes it. The alternative is
// dropping the row from under the operator the moment they act on it, which is
// worse.
//
// It lives beside the keys rather than at a call site for the reason at the top
// of this file: a key spelled out by hand is how a write updates the server and
// leaves the table showing the old row.
export function writeOrganizationToCache(
  qc: QueryClient,
  org: AdminOrganization,
): void {
  // The detail route takes either, and each is its own entry.
  qc.setQueryData(organizationQuery(org.id).queryKey, org);
  if (org.slug) qc.setQueryData(organizationQuery(org.slug).queryKey, org);

  // Every filter and every page, because the operator can act on a row from any
  // of them and the rest stay in the cache behind it.
  //
  // The early return saves the rebuild on a page the record is not on. It is
  // an allocation, not a correctness property: React Query hands back the old
  // reference for a deeply equal result either way, so a page that never held
  // the record keeps its identity with or without this.
  qc.setQueriesData<ListOrganizationsResult>(
    { queryKey: organizationsListQuery().queryKey },
    (previous) => {
      if (!previous?.organizations.some((row) => row.id === org.id)) {
        return previous;
      }
      return {
        ...previous,
        organizations: previous.organizations.map((row) =>
          row.id === org.id ? org : row,
        ),
      };
    },
  );

  // Refetched, not written: the response holds one record and these are counts
  // over all of them.
  invalidateOrganizationStats(qc);
}

// Keep the mutation response in paged lists so an acted-on row stays put, but
// ask the canonical detail endpoint for the record again. Both route addresses
// are invalidated because the active page may have been opened by id or slug.
export function invalidateOrganizationDetails(
  qc: QueryClient,
  org: AdminOrganization,
): void {
  void qc.invalidateQueries({
    queryKey: organizationQuery(org.id).queryKey,
    exact: true,
  });
  if (org.slug) {
    void qc.invalidateQueries({
      queryKey: organizationQuery(org.slug).queryKey,
      exact: true,
    });
  }
}

/**
 * The other half of the cancel above, for a write that never lands. The stats
 * read it dropped has nothing to replace it, and a first read cancelled before
 * its answer holds no figures to fall back on, so the strip keeps three dashes
 * until a focus or a remount asks again.
 *
 * Not awaited anywhere: the counts are the last thing on the page to matter.
 */
export function invalidateOrganizationStats(qc: QueryClient): void {
  void qc.invalidateQueries({ queryKey: organizationsStatsQuery.queryKey });
}

// For a write that answers with ids rather than records, so there is nothing to
// put in the cache. Every key and the whole of each: the operator can act on
// rows from any page under any filter.
export function invalidateOrganizations(qc: QueryClient): Promise<void> {
  return Promise.all(
    ORGANIZATION_CACHES.map((queryKey) => qc.invalidateQueries({ queryKey })),
  ).then(() => undefined);
}

// The organization is part of the key, not just the request: the same slug names
// a different project in each one, so two organizations must not share a cache
// entry. It is the route's own address for the organization, id or slug as
// typed, because the breadcrumb builds this key from route params alone and can
// never know the resolved id.
export function projectQuery(
  idOrSlug: string,
  organizationIdOrSlug?: string,
): AdminQuery<
  AdminProjectDetail,
  readonly ["gram-admin-project", string, string | null]
> {
  return queryOptions({
    queryKey: [
      "gram-admin-project",
      idOrSlug,
      organizationIdOrSlug ?? null,
    ] as const,
    queryFn: () => getProject(idOrSlug, organizationIdOrSlug),
  });
}

// A redeploy adds a deployment, so every read of a project's counts is stale.
export function invalidateProjects(qc: QueryClient): Promise<void> {
  return qc.invalidateQueries({ queryKey: ["gram-admin-project"] });
}

export function usersListQuery(
  params: Parameters<typeof listUsers>[0],
): AdminQuery<
  Awaited<ReturnType<typeof listUsers>>,
  readonly ["admin", "users", Parameters<typeof listUsers>[0]]
> {
  return queryOptions({
    queryKey: ["admin", "users", params] as const,
    queryFn: ({ signal }) => listUsers(params, signal),
  });
}
export function userOrganizationsListQuery(
  params: Parameters<typeof listUserOrganizations>[0],
): AdminQuery<
  Awaited<ReturnType<typeof listUserOrganizations>>,
  readonly [
    "admin",
    "user-organizations",
    Parameters<typeof listUserOrganizations>[0],
  ]
> {
  return queryOptions({
    queryKey: ["admin", "user-organizations", params] as const,
    queryFn: ({ signal }) => listUserOrganizations(params, signal),
  });
}

function createAdminListCustomDomainsQuery(
  request: AdminListCustomDomainsRequest,
) {
  const generated = buildAdminListCustomDomainsQuery(
    redirectingClient(),
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

// Every live custom domain, or the one an organization owns. Both filters are
// applied by the server, so the query key carries them.
export function adminListCustomDomainsQuery(
  request: AdminListCustomDomainsRequest = {},
): ReturnType<typeof createAdminListCustomDomainsQuery> {
  return createAdminListCustomDomainsQuery(request);
}

export function assistantMigrationOrganizationsQuery(): AdminQuery<
  Awaited<ReturnType<typeof listAssistantMigrationOrganizations>>,
  readonly ["admin", "assistant-migration-organizations"]
> {
  return queryOptions({
    queryKey: ["admin", "assistant-migration-organizations"] as const,
    queryFn: listAssistantMigrationOrganizations,
  });
}

function createAIProductsListQuery(request: AdminListAIProductsRequest) {
  const generated = buildAdminListAIProductsQuery(redirectingClient(), request);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

// Products in the AI client catalog. The server applies both filters.
export function aiProductsListQuery(
  request: AdminListAIProductsRequest = {},
): ReturnType<typeof createAIProductsListQuery> {
  return createAIProductsListQuery(request);
}

// Every list of products, whatever its filters, for invalidation.
export const aiProductsListKey = [
  "@gram/admin-client",
  "admin",
  "listAIProducts",
] as const;

// The crumb watches this key, since a product names itself displayName.
export function aiProductNameKey(id: string): readonly [string, string] {
  return ["gram-admin-ai-product-name", id] as const;
}

function createAIProductQuery(id: string) {
  const generated = buildAdminGetAIProductQuery(redirectingClient(), { id });
  return queryOptions({
    ...generated,
    queryFn: async (context) => {
      const product = await redirecting(generated.queryFn(context));
      context.client.setQueryData(aiProductNameKey(id), {
        name: product.displayName,
      });
      return product;
    },
  });
}

export function aiProductQuery(
  id: string,
): ReturnType<typeof createAIProductQuery> {
  return createAIProductQuery(id);
}

function createCIMDCandidatesListQuery(
  request: AdminListCIMDClientCandidatesRequest,
) {
  const generated = buildAdminListCIMDClientCandidatesQuery(
    redirectingClient(),
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

// The review queue of uncovered CIMD clients. The server applies both filters.
export function cimdCandidatesListQuery(
  request: AdminListCIMDClientCandidatesRequest = {},
): ReturnType<typeof createCIMDCandidatesListQuery> {
  return createCIMDCandidatesListQuery(request);
}

// Every list of the queue, whatever its filters, for invalidation.
export const cimdCandidatesListKey = [
  "@gram/admin-client",
  "admin",
  "listCIMDClientCandidates",
] as const;

// Every candidate detail, for invalidation after a catalog write that can
// return an approved client to review.
export const cimdCandidateDetailsKey = [
  "@gram/admin-client",
  "admin",
  "getCIMDClientCandidate",
] as const;

// The crumb watches this key, since a candidate names itself by client name
// or URL.
export function cimdCandidateNameKey(id: string): readonly [string, string] {
  return ["gram-admin-cimd-candidate-name", id] as const;
}

function createCIMDCandidateQuery(id: string) {
  const generated = buildAdminGetCIMDClientCandidateQuery(redirectingClient(), {
    id,
  });
  return queryOptions({
    ...generated,
    queryFn: async (context) => {
      const detail = await redirecting(generated.queryFn(context));
      context.client.setQueryData(cimdCandidateNameKey(id), {
        name: cimdCandidateName(detail.candidate),
      });
      return detail;
    },
  });
}

export function cimdCandidateQuery(
  id: string,
): ReturnType<typeof createCIMDCandidateQuery> {
  return createCIMDCandidateQuery(id);
}

export const pluginRepositoryMigrationInventoryKey = [
  "plugin-repository-migrations",
] as const;

export function pluginRepositoryMigrationsListQuery(
  request: AdminListPluginRepositoryMigrationsRequest = {},
): AdminQuery<
  AdminPluginRepositoryMigrationList,
  readonly [
    ...typeof pluginRepositoryMigrationInventoryKey,
    AdminListPluginRepositoryMigrationsRequest,
  ]
> {
  return queryOptions({
    queryKey: [...pluginRepositoryMigrationInventoryKey, request] as const,
    queryFn: ({ signal }) =>
      redirecting(
        unwrapAsync(
          adminListPluginRepositoryMigrations(redirectingClient(), request, {
            signal,
          }),
        ),
      ),
  });
}

export function pluginRepositoryMigrationsSearchQuery(
  search: string,
): ReturnType<typeof pluginRepositoryMigrationsListQuery> {
  return {
    ...pluginRepositoryMigrationsListQuery({ search }),
    staleTime: 30_000,
    retry: false,
  };
}

// The latest chat transcript backfill, or a null run when there is none, and
// the speed limit.
export const chatTranscriptBackfillQuery = queryOptions({
  queryKey: ["gram-admin-chat-transcript-backfill"] as const,
  queryFn: getChatTranscriptBackfill,
  retry: false,
});

// Every organization by name.
export const chatTranscriptOrganizationsQuery = queryOptions({
  queryKey: ["gram-admin-chat-transcript-organizations"] as const,
  queryFn: listChatTranscriptOrganizations,
});

// One organization's projects, each with its mode and counts. Like the counts of
// all organizations, nothing refetches them on their own.
export const chatTranscriptProjectsKey = [
  "gram-admin-chat-transcript-projects",
] as const;

export function chatTranscriptProjectsQuery(
  organizationId: string,
): AdminQuery<
  ChatTranscriptProject[],
  readonly ["gram-admin-chat-transcript-projects", string]
> {
  return queryOptions({
    queryKey: [...chatTranscriptProjectsKey, organizationId] as const,
    queryFn: () => listChatTranscriptProjects(organizationId),
    staleTime: Infinity,
    retry: false,
  });
}

// How much of each organization is sealed. The server counts every message for
// it, so it answers a page of organizations at a time, and nothing refetches it
// on its own. Each page is published as it lands: until the last one, the data
// covers only some organizations and the query is still fetching.
const chatTranscriptCompletionKey = [
  "gram-admin-chat-transcript-completion",
] as const;

export const chatTranscriptCompletionQuery = queryOptions({
  queryKey: chatTranscriptCompletionKey,
  queryFn: async ({ client, signal }) => {
    const previous = client.getQueryData<
      ReadonlyMap<string, ChatTranscriptCompletion>
    >(chatTranscriptCompletionKey);
    const counted = new Map(previous);
    let cursor: string | undefined;
    do {
      const page = await listChatTranscriptCompletion(cursor, signal);
      for (const row of page.organizations)
        counted.set(row.organization_id, row);
      client.setQueryData(chatTranscriptCompletionKey, new Map(counted));
      cursor = page.next_cursor;
    } while (cursor);
    return counted as ReadonlyMap<string, ChatTranscriptCompletion>;
  },
  staleTime: Infinity,
  retry: false,
});
