import { adminApplyPluginRepositoryMigrations } from "@gram/admin-client/funcs/adminApplyPluginRepositoryMigrations";
import { adminReprovisionPluginRepository } from "@gram/admin-client/funcs/adminReprovisionPluginRepository";
import { adminDecideCIMDClientCandidate } from "@gram/admin-client/funcs/adminDecideCIMDClientCandidate";
import { adminCreateAIProduct } from "@gram/admin-client/funcs/adminCreateAIProduct";
import { adminUpdateAIProduct } from "@gram/admin-client/funcs/adminUpdateAIProduct";
import { adminDeleteAIProduct } from "@gram/admin-client/funcs/adminDeleteAIProduct";
import { adminRestoreAIProduct } from "@gram/admin-client/funcs/adminRestoreAIProduct";
import { adminCreateAIProductDocument } from "@gram/admin-client/funcs/adminCreateAIProductDocument";
import { adminSetAIProductDocumentEnabled } from "@gram/admin-client/funcs/adminSetAIProductDocumentEnabled";
import { adminDeleteAIProductDocument } from "@gram/admin-client/funcs/adminDeleteAIProductDocument";
import { adminReverifyAIProductDocument } from "@gram/admin-client/funcs/adminReverifyAIProductDocument";
import { adminApproveCIMDClientCandidate } from "@gram/admin-client/funcs/adminApproveCIMDClientCandidate";
import type { AdminAIProductDocumentCheck } from "@gram/admin-client/models/components/adminaiproductdocumentcheck";
import type { ApproveCIMDClientCandidateRequestBody } from "@gram/admin-client/models/components/approvecimdclientcandidaterequestbody";
import type { AdminAIProduct } from "@gram/admin-client/models/components/adminaiproduct";
import type { CreateAIProductRequestBody } from "@gram/admin-client/models/components/createaiproductrequestbody";
import type { UpdateAIProductRequestBody } from "@gram/admin-client/models/components/updateaiproductrequestbody";
import type { CreateAIProductDocumentRequestBody } from "@gram/admin-client/models/components/createaiproductdocumentrequestbody";
import type { AdminCIMDClientCandidateDetail } from "@gram/admin-client/models/components/admincimdclientcandidatedetail";
import type { DecideCIMDClientCandidateRequestBody } from "@gram/admin-client/models/components/decidecimdclientcandidaterequestbody";
import type { AdminPluginRepositoryMigrationOutcome } from "@gram/admin-client/models/components/adminpluginrepositorymigrationoutcome";
import type { AdminPluginRepositoryReprovisionResult } from "@gram/admin-client/models/components/adminpluginrepositoryreprovisionresult";
import type { AdminPluginRepositoryMigrationEntry } from "@gram/admin-client/models/components/adminpluginrepositorymigrationentry";
import {
  redirecting,
  redirectingClient as sharedRedirectingClient,
} from "@/lib/adminSdkClient";
export { isRedirectingToLogin, redirectOnUnauthorized } from "@/lib/adminAuth";

import {
  buildAdminCurateRegistryPromotionCandidateMutation,
  type AdminCurateRegistryPromotionCandidateMutationData,
  type AdminCurateRegistryPromotionCandidateMutationError,
  type AdminCurateRegistryPromotionCandidateMutationVariables,
} from "@gram/admin-client/react-query/adminCurateRegistryPromotionCandidate";
import {
  buildAdminRetryRegistryPromotionDocsMutation,
  type AdminRetryRegistryPromotionDocsMutationData,
  type AdminRetryRegistryPromotionDocsMutationError,
  type AdminRetryRegistryPromotionDocsMutationVariables,
} from "@gram/admin-client/react-query/adminRetryRegistryPromotionDocs";
import type {
  AdminPromoteRegistryCandidateMutationData,
  AdminPromoteRegistryCandidateMutationError,
  AdminPromoteRegistryCandidateMutationVariables,
} from "@gram/admin-client/react-query/adminPromoteRegistryCandidate";
import { buildAdminListRegistryPromotionCandidatesQuery } from "@gram/admin-client/react-query/adminListRegistryPromotionCandidates.core";
import { buildAdminGetRegistryPromotionCandidateMutation } from "@gram/admin-client/react-query/adminGetRegistryPromotionCandidate";
import { buildAdminPromoteRegistryCandidateMutation } from "@gram/admin-client/react-query/adminPromoteRegistryCandidate";
import type { AdminListRegistryPromotionCandidatesRequest } from "@gram/admin-client/models/operations/adminlistregistrypromotioncandidates";
import type { GetRegistryPromotionCandidateRequestBody } from "@gram/admin-client/models/components/getregistrypromotioncandidaterequestbody";
import type { AdminInferenceKey } from "@gram/admin-client/models/components/admininferencekey";
import { buildAdminListTailscaleOAuthMigrationQuery } from "@gram/admin-client/react-query/adminListTailscaleOAuthMigration.core";
import { buildAdminRunTailscaleOAuthMigrationStepMutation } from "@gram/admin-client/react-query/adminRunTailscaleOAuthMigrationStep";
import type { AdminTailscaleOAuthMigrationOrganization } from "@gram/admin-client/models/components/admintailscaleoauthmigrationorganization";
import type { AdminTailscaleOAuthMigrationOrganizations } from "@gram/admin-client/models/components/admintailscaleoauthmigrationorganizations";
import type { Step as TailscaleOAuthMigrationStep } from "@gram/admin-client/models/components/runtailscaleoauthmigrationsteprequestbody";
import { buildAdminGetSecretBackfillsQuery } from "@gram/admin-client/react-query/adminGetSecretBackfills.core";
import { buildAdminPreviewIdleAPIKeyRevocationQuery } from "@gram/admin-client/react-query/adminPreviewIdleAPIKeyRevocation.core";
import { buildAdminRunIdleAPIKeyRevocationMutation } from "@gram/admin-client/react-query/adminRunIdleAPIKeyRevocation";
import type { AdminIdleAPIKeyRevocationPreview } from "@gram/admin-client/models/components/adminidleapikeyrevocationpreview";
import type { AdminIdleAPIKeyRevocationRun } from "@gram/admin-client/models/components/adminidleapikeyrevocationrun";
import { buildAdminRunMarketplaceTokenBackfillMutation } from "@gram/admin-client/react-query/adminRunMarketplaceTokenBackfill";
import { buildAdminRunRunnerKeyOrganizationBackfillMutation } from "@gram/admin-client/react-query/adminRunRunnerKeyOrganizationBackfill";
import type { AdminMarketplaceTokenBackfill } from "@gram/admin-client/models/components/adminmarketplacetokenbackfill";
import type { AdminRunnerKeyOrganizationBackfill } from "@gram/admin-client/models/components/adminrunnerkeyorganizationbackfill";
import type { AdminSecretBackfills } from "@gram/admin-client/models/components/adminsecretbackfills";
import { buildAdminGetOrganizationEncryptionQuery } from "@gram/admin-client/react-query/adminGetOrganizationEncryption.core";
import { buildAdminListOrganizationEncryptionTransitionsQuery } from "@gram/admin-client/react-query/adminListOrganizationEncryptionTransitions.core";
import { buildAdminEnrollOrganizationEncryptionMutation } from "@gram/admin-client/react-query/adminEnrollOrganizationEncryption";
import { buildAdminRollbackOrganizationEncryptionMutation } from "@gram/admin-client/react-query/adminRollbackOrganizationEncryption";
import { buildAdminRunOrganizationEncryptionMutation } from "@gram/admin-client/react-query/adminRunOrganizationEncryption";
import { buildAdminFinalizeOrganizationEncryptionMutation } from "@gram/admin-client/react-query/adminFinalizeOrganizationEncryption";
import type { AdminOrganizationEncryption } from "@gram/admin-client/models/components/adminorganizationencryption";
import type { AdminOrganizationEncryptionFinalizeResult } from "@gram/admin-client/models/components/adminorganizationencryptionfinalizeresult";
import type { AdminOrganizationEncryptionTransitionList } from "@gram/admin-client/models/components/adminorganizationencryptiontransitionlist";
import type { AdminOrganizationEncryptionUseCase } from "@gram/admin-client/models/components/adminorganizationencryptionusecase";
import type { AdminListOrganizationEncryptionTransitionsRequest } from "@gram/admin-client/models/operations/adminlistorganizationencryptiontransitions";
import { buildAdminGetOrganizationDcrUsageQuery } from "@gram/admin-client/react-query/adminGetOrganizationDcrUsage.core";
import { buildAdminPreviewDcrAdmissionChangeQuery } from "@gram/admin-client/react-query/adminPreviewDcrAdmissionChange.core";
import { buildAdminSetDcrAdmissionModeMutation } from "@gram/admin-client/react-query/adminSetDcrAdmissionMode";
import type { AdminDcrAdmissionChange } from "@gram/admin-client/models/components/admindcradmissionchange";
import type { AdminDcrUsageReport } from "@gram/admin-client/models/components/admindcrusagereport";
import { buildAdminGetInferenceKeysQuery } from "@gram/admin-client/react-query/adminGetInferenceKeys.core";
import type { AdminInferenceKeyRepairResult } from "@gram/admin-client/models/components/admininferencekeyrepairresult";
import { buildAdminRepairInferenceKeyMutation } from "@gram/admin-client/react-query/adminRepairInferenceKey";
import type { RepairInferenceKeyRequestBody } from "@gram/admin-client/models/components/repairinferencekeyrequestbody";
import type {
  AdminSetRegistryEntryPublishedMutationData,
  AdminSetRegistryEntryPublishedMutationError,
  AdminSetRegistryEntryPublishedMutationVariables,
} from "@gram/admin-client/react-query/adminSetRegistryEntryPublished";
import type {
  AdminSaveRegistryEntryMutationData,
  AdminSaveRegistryEntryMutationError,
  AdminSaveRegistryEntryMutationVariables,
} from "@gram/admin-client/react-query/adminSaveRegistryEntry";
import type {
  AdminCreateRegistryEntryMutationData,
  AdminCreateRegistryEntryMutationError,
  AdminCreateRegistryEntryMutationVariables,
} from "@gram/admin-client/react-query/adminCreateRegistryEntry";
import type { AdminListRegistryEntriesRequest } from "@gram/admin-client/models/operations/adminlistregistryentries";
import { buildAdminListRegistryEntriesQuery } from "@gram/admin-client/react-query/adminListRegistryEntries.core";
import { buildAdminGetRegistryEntryQuery } from "@gram/admin-client/react-query/adminGetRegistryEntry.core";
import { buildAdminGetRegistryOktaCandidatesQuery } from "@gram/admin-client/react-query/adminGetRegistryOktaCandidates.core";
import { buildAdminListRegistryOktaUnmappedQuery } from "@gram/admin-client/react-query/adminListRegistryOktaUnmapped.core";
import { buildAdminCreateRegistryEntryMutation } from "@gram/admin-client/react-query/adminCreateRegistryEntry";
import {
  registryEntryName,
  registryEntryNameKey,
} from "@/lib/registryEntryName";
import { buildAdminSaveRegistryEntryMutation } from "@gram/admin-client/react-query/adminSaveRegistryEntry";
import { buildAdminSetRegistryEntryPublishedMutation } from "@gram/admin-client/react-query/adminSetRegistryEntryPublished";
import type { UseQueryOptions } from "@tanstack/react-query";
import type { AdminMeterUsageResponse } from "@gram/admin-client/models/components/adminmeterusageresponse";
import { buildAdminGetMeterUsageQuery } from "@gram/admin-client/react-query/adminGetMeterUsage.core";
import type { AdminGetMeterUsageRequest } from "@gram/admin-client/models/operations/admingetmeterusage";
import type { AdminSpendBreakdownResponse } from "@gram/admin-client/models/components/adminspendbreakdownresponse";
import { buildAdminGetSpendBreakdownQuery } from "@gram/admin-client/react-query/adminGetSpendBreakdown.core";
import type { AdminGetSpendBreakdownRequest } from "@gram/admin-client/models/operations/admingetspendbreakdown";
import type { AdminCustomerUsageResponse } from "@gram/admin-client/models/components/admincustomerusageresponse";
import { buildAdminListCustomerUsageQuery } from "@gram/admin-client/react-query/adminListCustomerUsage.core";
import type { AdminListCustomerUsageRequest } from "@gram/admin-client/models/operations/adminlistcustomerusage";
import { buildAdminDescribeMcpServerHealthQuery } from "@gram/admin-client/react-query/adminDescribeMcpServerHealth.core";
import { buildAdminGetMcpServerToolCallsQuery } from "@gram/admin-client/react-query/adminGetMcpServerToolCalls.core";
import { buildAdminSetMcpServerScopePinMutation } from "@gram/admin-client/react-query/adminSetMcpServerScopePin";
import type { SetMcpServerScopePinRequestBody } from "@gram/admin-client/models/components/setmcpserverscopepinrequestbody";
import type { AdminMcpServerResourceScopes } from "@gram/admin-client/models/components/adminmcpserverresourcescopes";
import { buildAdminChangeTrialEndDateMutation } from "@gram/admin-client/react-query/adminChangeTrialEndDate";
import type { ChangeTrialEndDateRequestBody } from "@gram/admin-client/models/components/changetrialenddaterequestbody";
import {
  buildAdminUploadPlatformImageMutation,
  type AdminUploadPlatformImageMutationVariables,
} from "@gram/admin-client/react-query/adminUploadPlatformImage";
import {
  buildAdminMigrateToGlobalIssuerMutation,
  type AdminMigrateToGlobalIssuerMutationVariables,
} from "@gram/admin-client/react-query/adminMigrateToGlobalIssuer";
import {
  buildAdminRefreshGlobalIssuerMetadataMutation,
  type AdminRefreshGlobalIssuerMetadataMutationVariables,
} from "@gram/admin-client/react-query/adminRefreshGlobalIssuerMetadata";
import {
  buildAdminFetchGlobalIssuerMetadataMutation,
  type AdminFetchGlobalIssuerMetadataMutationVariables,
} from "@gram/admin-client/react-query/adminFetchGlobalIssuerMetadata";
import {
  buildAdminDeleteGlobalIssuerMutation,
  type AdminDeleteGlobalIssuerMutationVariables,
} from "@gram/admin-client/react-query/adminDeleteGlobalIssuer";
import {
  buildAdminUpdateGlobalIssuerMutation,
  type AdminUpdateGlobalIssuerMutationVariables,
} from "@gram/admin-client/react-query/adminUpdateGlobalIssuer";
import {
  buildAdminCreateGlobalIssuerMutation,
  type AdminCreateGlobalIssuerMutationVariables,
} from "@gram/admin-client/react-query/adminCreateGlobalIssuer";
import { buildAdminServeImageQuery } from "@gram/admin-client/react-query/adminServeImage.core";
import { adminGetStripeSubscriptionCandidate } from "@gram/admin-client/funcs/adminGetStripeSubscriptionCandidate";
import { buildAdminDisableOrganizationMutation } from "@gram/admin-client/react-query/adminDisableOrganization";
import { buildAdminEnableOrganizationMutation } from "@gram/admin-client/react-query/adminEnableOrganization";
import { buildAdminResolveOrganizationsMutation } from "@gram/admin-client/react-query/adminResolveOrganizations";
import { buildAdminBulkDisableOrganizationsMutation } from "@gram/admin-client/react-query/adminBulkDisableOrganizations";
import type { ResolveOrganizationsRequestBody } from "@gram/admin-client/models/components/resolveorganizationsrequestbody";
import type { AdminResolveOrganizationsResult } from "@gram/admin-client/models/components/adminresolveorganizationsresult";
import type { BulkDisableOrganizationsRequestBody } from "@gram/admin-client/models/components/bulkdisableorganizationsrequestbody";
import type { AdminBulkDisableOrganizationsResult } from "@gram/admin-client/models/components/adminbulkdisableorganizationsresult";
import { buildAdminExtendTrialMutation } from "@gram/admin-client/react-query/adminExtendTrial";
import { buildAdminRearmTrialMutation } from "@gram/admin-client/react-query/adminRearmTrial";
import { buildAdminSetStripeSubscriptionMutation } from "@gram/admin-client/react-query/adminSetStripeSubscription";
import { buildAdminStartTrialMutation } from "@gram/admin-client/react-query/adminStartTrial";
import type { AdminOrganization as SdkAdminOrganization } from "@gram/admin-client/models/components/adminorganization";
import type { AdminStripeSubscriptionCandidate } from "@gram/admin-client/models/components/adminstripesubscriptioncandidate";
import type { DisableOrganizationRequestBody } from "@gram/admin-client/models/components/disableorganizationrequestbody";
import type { EnableOrganizationRequestBody } from "@gram/admin-client/models/components/enableorganizationrequestbody";
import type { ExtendTrialRequestBody } from "@gram/admin-client/models/components/extendtrialrequestbody";
import type { RearmTrialRequestBody } from "@gram/admin-client/models/components/rearmtrialrequestbody";
import type { SetStripeSubscriptionRequestBody } from "@gram/admin-client/models/components/setstripesubscriptionrequestbody";
import type { StartTrialRequestBody } from "@gram/admin-client/models/components/starttrialrequestbody";
import type { AdminGetStripeSubscriptionCandidateRequest } from "@gram/admin-client/models/operations/admingetstripesubscriptioncandidate";
import { unwrapAsync } from "@gram/admin-client/types/fp";
import type { AdminOrganization } from "@/lib/gramAdminApi";
import { buildAdminGetGlobalIssuerMigratePreflightQuery } from "@gram/admin-client/react-query/adminGetGlobalIssuerMigratePreflight.core";
import { buildAdminGetGlobalIssuerDuplicatePreflightQuery } from "@gram/admin-client/react-query/adminGetGlobalIssuerDuplicatePreflight.core";
import { buildAdminListGlobalIssuerConvergenceCandidatesQuery } from "@gram/admin-client/react-query/adminListGlobalIssuerConvergenceCandidates.core";
import { buildAdminListGlobalIssuersQuery } from "@gram/admin-client/react-query/adminListGlobalIssuers.core";
import { buildAdminGetGlobalIssuerQuery } from "@gram/admin-client/react-query/adminGetGlobalIssuer.core";
import {
  infiniteQueryOptions,
  queryOptions,
  useMutation,
  type UseMutationOptions,
  type UseMutationResult,
} from "@tanstack/react-query";

import { GramCore } from "@gram/admin-client/core";
import { buildAdminGetSessionQuery } from "@gram/admin-client/react-query/adminGetSession.core";
import {
  buildAdminListOrganizationActivityInfiniteQuery,
  type AdminListOrganizationActivityPageParams,
} from "@gram/admin-client/react-query/adminListOrganizationActivity.core";
import { buildAdminOrganizationFeaturesQuery } from "@gram/admin-client/react-query/adminOrganizationFeatures.core";
import { buildAdminOnboardingStackOptionsQuery } from "@gram/admin-client/react-query/adminOnboardingStackOptions.core";
import { buildAdminOrganizationOnboardingStackQuery } from "@gram/admin-client/react-query/adminOrganizationOnboardingStack.core";
import { buildAdminOnboardingStepsQuery } from "@gram/admin-client/react-query/adminOnboardingSteps.core";
import { buildSetAdminOrganizationOnboardingStackMutation } from "@gram/admin-client/react-query/setAdminOrganizationOnboardingStack";
import type { AdminOnboardingStack } from "@gram/admin-client/models/components/adminonboardingstack";
import type { SetOrganizationOnboardingStackRequestBody } from "@gram/admin-client/models/components/setorganizationonboardingstackrequestbody";
import { buildSetAdminOrganizationFeatureMutation } from "@gram/admin-client/react-query/setAdminOrganizationFeature";
import type { ProductFeatures } from "@gram/admin-client/models/components/productfeatures";
import type { SetOrganizationFeatureRequestBody } from "@gram/admin-client/models/components/setorganizationfeaturerequestbody";
import type { AdminGetOrganizationFeaturesRequest } from "@gram/admin-client/models/operations/admingetorganizationfeatures";

// Speakeasy requires an absolute base URL. Keep the generated client private so
// callers cannot replace this origin or supply raw SDK/request options. Browser
// fetch defaults preserve the ambient first-party gram_admin cookie; do not set
// credentials, mode, Authorization, or Cookie here.
const mutationClient = new GramCore({ serverURL: window.location.origin });
const redirectingClient = sharedRedirectingClient();

function createAdminSessionQuery() {
  const generated = buildAdminGetSessionQuery(redirectingClient);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    staleTime: Infinity,
  });
}

export function adminSessionQuery(): ReturnType<
  typeof createAdminSessionQuery
> {
  return createAdminSessionQuery();
}

export function organizationMeterUsageQuery(
  request: AdminGetMeterUsageRequest,
): UseQueryOptions<AdminMeterUsageResponse> {
  const generated = buildAdminGetMeterUsageQuery(redirectingClient, request);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    staleTime: 30_000,
  });
}
export function customerUsageQuery(
  request: AdminListCustomerUsageRequest,
): UseQueryOptions<AdminCustomerUsageResponse> {
  const generated = buildAdminListCustomerUsageQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    staleTime: 30_000,
  });
}
export function organizationSpendBreakdownQuery(
  request: AdminGetSpendBreakdownRequest,
): UseQueryOptions<AdminSpendBreakdownResponse> {
  const generated = buildAdminGetSpendBreakdownQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    staleTime: 30_000,
  });
}

// Keyed on the route's own address for the organization, id or slug as typed,
// the way `projectQuery` is, so the name entry the breadcrumb watches can be
// built from the route alone. A missing window is the default one.
function mcpServerHealthKey(
  organizationIdOrSlug: string,
  projectId: string,
  mcpServerId: string,
  windowDays: 14 | 30 | 90 = 14,
): readonly [string, string, string, string, number] {
  return [
    "gram-admin-mcp-server-health",
    organizationIdOrSlug,
    projectId,
    mcpServerId,
    windowDays,
  ] as const;
}

// The server's name alone, with no window in the key, for the breadcrumb.
// Every window's health read writes it as it lands, so changing the window
// never empties the crumb while the new answer is on its way.
export function mcpServerNameKey(
  organizationIdOrSlug: string,
  projectId: string,
  mcpServerId: string,
): readonly [string, string, string, string] {
  return [
    "gram-admin-mcp-server-name",
    organizationIdOrSlug,
    projectId,
    mcpServerId,
  ] as const;
}

type McpServerHealthRequest = {
  organizationId: string;
  projectId: string;
  mcpServerId: string;
  windowDays: 14 | 30 | 90;
};

export function mcpServerHealthQuery(
  organizationIdOrSlug: string,
  request: McpServerHealthRequest,
): ReturnType<typeof createMcpServerHealthQuery> {
  return createMcpServerHealthQuery(organizationIdOrSlug, request);
}

function createMcpServerHealthQuery(
  organizationIdOrSlug: string,
  request: McpServerHealthRequest,
) {
  const generated = buildAdminDescribeMcpServerHealthQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    queryKey: mcpServerHealthKey(
      organizationIdOrSlug,
      request.projectId,
      request.mcpServerId,
      request.windowDays,
    ),
    queryFn: async (context) => {
      const health = await redirecting(generated.queryFn(context));
      context.client.setQueryData(
        mcpServerNameKey(
          organizationIdOrSlug,
          request.projectId,
          request.mcpServerId,
        ),
        { name: health.server.name },
      );
      return health;
    },
    staleTime: 30_000,
  });
}

// Every health read in one project. A pin applies to every server in the
// project that shares its upstream URL, so a pin write changes what each of
// them reports.
export function mcpServerHealthProjectKey(
  organizationIdOrSlug: string,
  projectId: string,
): readonly [string, string, string] {
  return [
    "gram-admin-mcp-server-health",
    organizationIdOrSlug,
    projectId,
  ] as const;
}

export function adminSetMcpServerScopePin(
  request: SetMcpServerScopePinRequestBody,
): Promise<AdminMcpServerResourceScopes> {
  return redirecting(
    buildAdminSetMcpServerScopePinMutation(redirectingClient).mutationFn({
      request,
    }),
  );
}

// Tool call telemetry for the same server, keyed the same way so the two
// queries for one page share every part of their key but the name.
function mcpServerToolCallsKey(
  organizationIdOrSlug: string,
  projectId: string,
  mcpServerId: string,
  windowDays: 14 | 30 | 90 = 14,
): readonly [string, string, string, string, number] {
  return [
    "gram-admin-mcp-server-tool-calls",
    organizationIdOrSlug,
    projectId,
    mcpServerId,
    windowDays,
  ] as const;
}

export function mcpServerToolCallsQuery(
  organizationIdOrSlug: string,
  request: McpServerHealthRequest,
): ReturnType<typeof createMcpServerToolCallsQuery> {
  return createMcpServerToolCallsQuery(organizationIdOrSlug, request);
}

function createMcpServerToolCallsQuery(
  organizationIdOrSlug: string,
  request: McpServerHealthRequest,
) {
  const generated = buildAdminGetMcpServerToolCallsQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    queryKey: mcpServerToolCallsKey(
      organizationIdOrSlug,
      request.projectId,
      request.mcpServerId,
      request.windowDays,
    ),
    queryFn: (context) => redirecting(generated.queryFn(context)),
    staleTime: 30_000,
  });
}

function createOrganizationFeaturesQuery(organizationId: string) {
  const request: AdminGetOrganizationFeaturesRequest = { organizationId };
  const generated = buildAdminOrganizationFeaturesQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

export function organizationFeaturesQuery(
  organizationId: string,
): ReturnType<typeof createOrganizationFeaturesQuery> {
  return createOrganizationFeaturesQuery(organizationId);
}

import { buildAdminOnboardingUseCasesQuery } from "@gram/admin-client/react-query/adminOnboardingUseCases.core";
import { buildCreateAdminOnboardingUseCaseMutation } from "@gram/admin-client/react-query/createAdminOnboardingUseCase";
import { buildUpdateAdminOnboardingUseCaseMutation } from "@gram/admin-client/react-query/updateAdminOnboardingUseCase";
import { buildDeleteAdminOnboardingUseCaseMutation } from "@gram/admin-client/react-query/deleteAdminOnboardingUseCase";
import { buildAdminOnboardingPlaybooksQuery } from "@gram/admin-client/react-query/adminOnboardingPlaybooks.core";
import { buildCreateAdminOnboardingPlaybookMutation } from "@gram/admin-client/react-query/createAdminOnboardingPlaybook";
import { buildUpdateAdminOnboardingPlaybookMutation } from "@gram/admin-client/react-query/updateAdminOnboardingPlaybook";
import { buildDeleteAdminOnboardingPlaybookMutation } from "@gram/admin-client/react-query/deleteAdminOnboardingPlaybook";
import { buildCloneAdminOnboardingPlaybookMutation } from "@gram/admin-client/react-query/cloneAdminOnboardingPlaybook";
import { buildAdminOrganizationOnboardingPlaybookQuery } from "@gram/admin-client/react-query/adminOrganizationOnboardingPlaybook.core";
import { buildAssignAdminOrganizationOnboardingPlaybookMutation } from "@gram/admin-client/react-query/assignAdminOrganizationOnboardingPlaybook";

// The stack form's options come from the support matrix catalog, which only
// changes on deploy, so the list is fetched once per session.
function createOnboardingStackOptionsQuery() {
  const generated = buildAdminOnboardingStackOptionsQuery(redirectingClient);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    staleTime: Infinity,
  });
}

export function onboardingStackOptionsQuery(): ReturnType<
  typeof createOnboardingStackOptionsQuery
> {
  return createOnboardingStackOptionsQuery();
}

function createOrganizationOnboardingStackQuery(organizationId: string) {
  const generated = buildAdminOrganizationOnboardingStackQuery(
    redirectingClient,
    { organizationId },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

export function organizationOnboardingStackQuery(
  organizationId: string,
): ReturnType<typeof createOrganizationOnboardingStackQuery> {
  return createOrganizationOnboardingStackQuery(organizationId);
}

const generatedOnboardingStackMutation =
  buildSetAdminOrganizationOnboardingStackMutation(mutationClient);

export function setAdminOrganizationOnboardingStack(
  request: SetOrganizationOnboardingStackRequestBody,
): Promise<AdminOnboardingStack> {
  return generatedOnboardingStackMutation.mutationFn({ request });
}

// Steps are defined in code and mirrored at start-up, so they only change on
// deploy.
function createOnboardingStepsQuery() {
  const generated = buildAdminOnboardingStepsQuery(redirectingClient);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    staleTime: Infinity,
  });
}

export function onboardingStepsQuery(): ReturnType<
  typeof createOnboardingStepsQuery
> {
  return createOnboardingStepsQuery();
}

function createOrganizationActivityQuery(organizationId: string) {
  const generated = buildAdminListOrganizationActivityInfiniteQuery(
    redirectingClient,
    { organizationId },
  );
  return infiniteQueryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    initialPageParam: undefined as AdminListOrganizationActivityPageParams,
    getNextPageParam: (lastPage) => lastPage["~next"],
  });
}

export function organizationActivityQuery(
  organizationId: string,
): ReturnType<typeof createOrganizationActivityQuery> {
  return createOrganizationActivityQuery(organizationId);
}

// Feature writes preserve their predecessor's in-place 401 behavior. No raw
// generated RequestOptions are accepted or forwarded.
const generatedFeatureMutation =
  buildSetAdminOrganizationFeatureMutation(mutationClient);

export function setAdminOrganizationFeature(
  request: SetOrganizationFeatureRequestBody,
): Promise<ProductFeatures> {
  return generatedFeatureMutation.mutationFn({ request });
}

type SetFeatureMutationOptions = Omit<
  UseMutationOptions<ProductFeatures, Error, SetOrganizationFeatureRequestBody>,
  "mutationFn" | "mutationKey"
>;

export function useSetAdminOrganizationFeatureMutation(
  options?: SetFeatureMutationOptions,
): UseMutationResult<
  ProductFeatures,
  Error,
  SetOrganizationFeatureRequestBody
> {
  return useMutation({
    ...options,
    mutationKey: ["@gram/admin-client", "admin", "adminSetOrganizationFeature"],
    mutationFn: setAdminOrganizationFeature,
  });
}

// The organization list, peek and overview all read the hand-written
// snake_case record with ISO-string dates, so every write that answers with
// the organization in its new state is reduced to that shape before it reaches
// the cache. Dates come back from the generated model as Date instances and go
// out as ISO strings; a field the server left out stays absent.
export function organizationFromSdk(
  org: SdkAdminOrganization,
): AdminOrganization {
  return {
    id: org.id,
    name: org.name,
    slug: org.slug,
    account_type: org.accountType,
    workos_id: org.workosId,
    workos_dashboard_url: org.workosDashboardUrl,
    stripe_customer_id: org.stripeCustomerId,
    stripe_subscription_id: org.stripeSubscriptionId,
    stripe_customer_dashboard_url: org.stripeCustomerDashboardUrl,
    stripe_subscription_dashboard_url: org.stripeSubscriptionDashboardUrl,
    whitelisted: org.whitelisted,
    internal: org.internal,
    disabled_at: org.disabledAt?.toISOString(),
    trial_state: org.trialState,
    trial_ends_at: org.trialEndsAt?.toISOString(),
    trial_tier: org.trialTier,
    trial_converted_at: org.trialConvertedAt?.toISOString(),
    trial_demoted_at: org.trialDemotedAt?.toISOString(),
    creation_source: org.creationSource,
    member_count: org.memberCount,
    created_at: org.createdAt.toISOString(),
    updated_at: org.updatedAt.toISOString(),
  };
}

// The organization lifecycle and trial writes below all answer with the record
// in its new state, so a caller updates its cache from the response rather
// than reading the record back. Disable, enable, extend and re-arm take the
// login redirect on a 401 like every other read and write of the record.
const disableOrganizationMutation =
  buildAdminDisableOrganizationMutation(redirectingClient);
const enableOrganizationMutation =
  buildAdminEnableOrganizationMutation(redirectingClient);
const setStripeSubscriptionMutation =
  buildAdminSetStripeSubscriptionMutation(redirectingClient);
const changeTrialEndDateMutation =
  buildAdminChangeTrialEndDateMutation(redirectingClient);

// Preview is a one-shot confirmation read of live Stripe state, not a
// typed-as-you-go query.
export function getStripeSubscriptionCandidate(
  request: AdminGetStripeSubscriptionCandidateRequest,
): Promise<AdminStripeSubscriptionCandidate> {
  return redirecting(
    unwrapAsync(
      adminGetStripeSubscriptionCandidate(redirectingClient, request),
    ),
  );
}

export async function setStripeSubscription(
  request: SetStripeSubscriptionRequestBody,
): Promise<AdminOrganization> {
  return organizationFromSdk(
    await redirecting(setStripeSubscriptionMutation.mutationFn({ request })),
  );
}

export async function changeTrialEndDate(
  request: ChangeTrialEndDateRequestBody,
): Promise<AdminOrganization> {
  return organizationFromSdk(
    await redirecting(changeTrialEndDateMutation.mutationFn({ request })),
  );
}

const extendTrialMutation = buildAdminExtendTrialMutation(redirectingClient);
const rearmTrialMutation = buildAdminRearmTrialMutation(redirectingClient);

export async function disableOrganization(
  request: DisableOrganizationRequestBody,
): Promise<AdminOrganization> {
  return organizationFromSdk(
    await redirecting(disableOrganizationMutation.mutationFn({ request })),
  );
}

export async function enableOrganization(
  request: EnableOrganizationRequestBody,
): Promise<AdminOrganization> {
  return organizationFromSdk(
    await redirecting(enableOrganizationMutation.mutationFn({ request })),
  );
}

// The days are added to the trial's current end date, not to today, so an
// extension applied early does not shorten the trial.
export async function extendTrial(
  request: ExtendTrialRequestBody,
): Promise<AdminOrganization> {
  return organizationFromSdk(
    await redirecting(extendTrialMutation.mutationFn({ request })),
  );
}

// Not an extension with a different verb. The days are the whole length of a
// fresh run counted from now, and the write also restores the organization's
// account type and whitelist flag and revives its model provider keys. Only a
// demoted trial can be re-armed; anything else is refused with a conflict.
export async function rearmTrial(
  request: RearmTrialRequestBody,
): Promise<AdminOrganization> {
  return organizationFromSdk(
    await redirecting(rearmTrialMutation.mutationFn({ request })),
  );
}

// Grants a new enterprise trial counted from now. Only an organization that
// has never trialled, or whose trial has expired without converting or being
// demoted, can be started; anything else is refused with a conflict. A start
// reports its own 401 in place rather than taking the login redirect, which
// would sign the operator back in behind the action they just took.
const startTrialMutation = buildAdminStartTrialMutation(mutationClient);

export async function startTrial(
  request: StartTrialRequestBody,
): Promise<AdminOrganization> {
  return organizationFromSdk(await startTrialMutation.mutationFn({ request }));
}

function createAdminGetGlobalIssuerQuery(
  request: Parameters<typeof buildAdminGetGlobalIssuerQuery>[1],
) {
  const generated = buildAdminGetGlobalIssuerQuery(redirectingClient, request);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

function createAdminListGlobalIssuersQuery(
  request: Parameters<typeof buildAdminListGlobalIssuersQuery>[1],
) {
  const generated = buildAdminListGlobalIssuersQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

function createAdminListGlobalIssuerConvergenceCandidatesQuery(
  request: Parameters<
    typeof buildAdminListGlobalIssuerConvergenceCandidatesQuery
  >[1],
) {
  const generated = buildAdminListGlobalIssuerConvergenceCandidatesQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

function createAdminGetGlobalIssuerDuplicatePreflightQuery(
  request: Parameters<
    typeof buildAdminGetGlobalIssuerDuplicatePreflightQuery
  >[1],
) {
  const generated = buildAdminGetGlobalIssuerDuplicatePreflightQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

function createAdminGetGlobalIssuerMigratePreflightQuery(
  request: Parameters<typeof buildAdminGetGlobalIssuerMigratePreflightQuery>[1],
) {
  const generated = buildAdminGetGlobalIssuerMigratePreflightQuery(
    redirectingClient,
    request,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

export function adminCreateGlobalIssuer(
  request: AdminCreateGlobalIssuerMutationVariables["request"],
): ReturnType<
  ReturnType<typeof buildAdminCreateGlobalIssuerMutation>["mutationFn"]
> {
  return redirecting(
    buildAdminCreateGlobalIssuerMutation(redirectingClient).mutationFn({
      request,
    }),
  );
}

export function adminUpdateGlobalIssuer(
  request: AdminUpdateGlobalIssuerMutationVariables["request"],
): ReturnType<
  ReturnType<typeof buildAdminUpdateGlobalIssuerMutation>["mutationFn"]
> {
  return redirecting(
    buildAdminUpdateGlobalIssuerMutation(redirectingClient).mutationFn({
      request,
    }),
  );
}

export function adminDeleteGlobalIssuer(
  request: AdminDeleteGlobalIssuerMutationVariables["request"],
): ReturnType<
  ReturnType<typeof buildAdminDeleteGlobalIssuerMutation>["mutationFn"]
> {
  return redirecting(
    buildAdminDeleteGlobalIssuerMutation(redirectingClient).mutationFn({
      request,
    }),
  );
}

export function adminFetchGlobalIssuerMetadata(
  request: AdminFetchGlobalIssuerMetadataMutationVariables["request"],
): ReturnType<
  ReturnType<typeof buildAdminFetchGlobalIssuerMetadataMutation>["mutationFn"]
> {
  return redirecting(
    buildAdminFetchGlobalIssuerMetadataMutation(redirectingClient).mutationFn({
      request,
    }),
  );
}

export function adminRefreshGlobalIssuerMetadata(
  request: AdminRefreshGlobalIssuerMetadataMutationVariables["request"],
): ReturnType<
  ReturnType<typeof buildAdminRefreshGlobalIssuerMetadataMutation>["mutationFn"]
> {
  return redirecting(
    buildAdminRefreshGlobalIssuerMetadataMutation(redirectingClient).mutationFn(
      { request },
    ),
  );
}

export function adminMigrateToGlobalIssuer(
  request: AdminMigrateToGlobalIssuerMutationVariables["request"],
): ReturnType<
  ReturnType<typeof buildAdminMigrateToGlobalIssuerMutation>["mutationFn"]
> {
  return redirecting(
    buildAdminMigrateToGlobalIssuerMutation(redirectingClient).mutationFn({
      request,
    }),
  );
}

export function adminUploadPlatformImage(
  request: AdminUploadPlatformImageMutationVariables["request"],
): ReturnType<
  ReturnType<typeof buildAdminUploadPlatformImageMutation>["mutationFn"]
> {
  return redirecting(
    buildAdminUploadPlatformImageMutation(redirectingClient).mutationFn({
      request,
    }),
  );
}

function createAdminIssuerImageQuery(id: string) {
  const generated = buildAdminServeImageQuery(redirectingClient, { id });
  return queryOptions({
    queryKey: generated.queryKey,
    queryFn: async (context) => {
      const response = await redirecting(generated.queryFn(context));
      return new Response(response.result, {
        headers: {
          "Content-Type":
            response.headers["Content-Type"]?.[0] ??
            response.headers["content-type"]?.[0] ??
            "application/octet-stream",
        },
      }).blob();
    },
  });
}

export function adminGetGlobalIssuerQuery(
  request: Parameters<typeof buildAdminGetGlobalIssuerQuery>[1],
): ReturnType<typeof createAdminGetGlobalIssuerQuery> {
  return createAdminGetGlobalIssuerQuery(request);
}

export function adminListGlobalIssuersQuery(
  request: Parameters<typeof buildAdminListGlobalIssuersQuery>[1],
): ReturnType<typeof createAdminListGlobalIssuersQuery> {
  return createAdminListGlobalIssuersQuery(request);
}

export function adminListGlobalIssuerConvergenceCandidatesQuery(
  request: Parameters<
    typeof buildAdminListGlobalIssuerConvergenceCandidatesQuery
  >[1],
): ReturnType<typeof createAdminListGlobalIssuerConvergenceCandidatesQuery> {
  return createAdminListGlobalIssuerConvergenceCandidatesQuery(request);
}

export function adminGetGlobalIssuerDuplicatePreflightQuery(
  request: Parameters<
    typeof buildAdminGetGlobalIssuerDuplicatePreflightQuery
  >[1],
): ReturnType<typeof createAdminGetGlobalIssuerDuplicatePreflightQuery> {
  return createAdminGetGlobalIssuerDuplicatePreflightQuery(request);
}

export function adminGetGlobalIssuerMigratePreflightQuery(
  request: Parameters<typeof buildAdminGetGlobalIssuerMigratePreflightQuery>[1],
): ReturnType<typeof createAdminGetGlobalIssuerMigratePreflightQuery> {
  return createAdminGetGlobalIssuerMigratePreflightQuery(request);
}

export function adminIssuerImageQuery(
  id: string,
): ReturnType<typeof createAdminIssuerImageQuery> {
  return createAdminIssuerImageQuery(id);
}

// Use cases and playbooks are edited in the admin dashboard, so their lists
// refetch like any other record.
function createOnboardingUseCasesQuery() {
  const generated = buildAdminOnboardingUseCasesQuery(redirectingClient);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

export function onboardingUseCasesQuery(): ReturnType<
  typeof createOnboardingUseCasesQuery
> {
  return createOnboardingUseCasesQuery();
}

const generatedCreateUseCase =
  buildCreateAdminOnboardingUseCaseMutation(mutationClient);
const generatedUpdateUseCase =
  buildUpdateAdminOnboardingUseCaseMutation(mutationClient);
const generatedDeleteUseCase =
  buildDeleteAdminOnboardingUseCaseMutation(mutationClient);

export function createAdminOnboardingUseCase(
  request: Parameters<typeof generatedCreateUseCase.mutationFn>[0]["request"],
): ReturnType<typeof generatedCreateUseCase.mutationFn> {
  return generatedCreateUseCase.mutationFn({ request });
}

export function updateAdminOnboardingUseCase(
  request: Parameters<typeof generatedUpdateUseCase.mutationFn>[0]["request"],
): ReturnType<typeof generatedUpdateUseCase.mutationFn> {
  return generatedUpdateUseCase.mutationFn({ request });
}

export function deleteAdminOnboardingUseCase(
  request: Parameters<typeof generatedDeleteUseCase.mutationFn>[0]["request"],
): ReturnType<typeof generatedDeleteUseCase.mutationFn> {
  return generatedDeleteUseCase.mutationFn({ request });
}

function createOnboardingPlaybooksQuery(organizationId?: string) {
  const generated = buildAdminOnboardingPlaybooksQuery(redirectingClient, {
    organizationId,
  });
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

/** The default playbooks, plus the organization's custom ones when named. */
export function onboardingPlaybooksQuery(
  organizationId?: string,
): ReturnType<typeof createOnboardingPlaybooksQuery> {
  return createOnboardingPlaybooksQuery(organizationId);
}

const generatedCreatePlaybook =
  buildCreateAdminOnboardingPlaybookMutation(mutationClient);
const generatedUpdatePlaybook =
  buildUpdateAdminOnboardingPlaybookMutation(mutationClient);
const generatedDeletePlaybook =
  buildDeleteAdminOnboardingPlaybookMutation(mutationClient);
const generatedClonePlaybook =
  buildCloneAdminOnboardingPlaybookMutation(mutationClient);

export function createAdminOnboardingPlaybook(
  request: Parameters<typeof generatedCreatePlaybook.mutationFn>[0]["request"],
): ReturnType<typeof generatedCreatePlaybook.mutationFn> {
  return generatedCreatePlaybook.mutationFn({ request });
}

export function updateAdminOnboardingPlaybook(
  request: Parameters<typeof generatedUpdatePlaybook.mutationFn>[0]["request"],
): ReturnType<typeof generatedUpdatePlaybook.mutationFn> {
  return generatedUpdatePlaybook.mutationFn({ request });
}

export function deleteAdminOnboardingPlaybook(
  request: Parameters<typeof generatedDeletePlaybook.mutationFn>[0]["request"],
): ReturnType<typeof generatedDeletePlaybook.mutationFn> {
  return generatedDeletePlaybook.mutationFn({ request });
}

export function cloneAdminOnboardingPlaybook(
  request: Parameters<typeof generatedClonePlaybook.mutationFn>[0]["request"],
): ReturnType<typeof generatedClonePlaybook.mutationFn> {
  return generatedClonePlaybook.mutationFn({ request });
}

function createOrganizationOnboardingPlaybookQuery(organizationId: string) {
  const generated = buildAdminOrganizationOnboardingPlaybookQuery(
    redirectingClient,
    { organizationId },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

export function organizationOnboardingPlaybookQuery(
  organizationId: string,
): ReturnType<typeof createOrganizationOnboardingPlaybookQuery> {
  return createOrganizationOnboardingPlaybookQuery(organizationId);
}

const generatedAssignPlaybook =
  buildAssignAdminOrganizationOnboardingPlaybookMutation(mutationClient);

export function assignAdminOrganizationOnboardingPlaybook(
  request: Parameters<typeof generatedAssignPlaybook.mutationFn>[0]["request"],
): ReturnType<typeof generatedAssignPlaybook.mutationFn> {
  return generatedAssignPlaybook.mutationFn({ request });
}

function createRegistryEntriesQuery(params: AdminListRegistryEntriesRequest) {
  const generated = buildAdminListRegistryEntriesQuery(
    redirectingClient,
    params,
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

function createRegistryEntryQuery(id: string) {
  const generated = buildAdminGetRegistryEntryQuery(redirectingClient, { id });
  return queryOptions({
    ...generated,
    queryFn: async (context) => {
      const entry = await redirecting(generated.queryFn(context));
      const name = registryEntryName(entry.dataJson);
      context.client.setQueryData(registryEntryNameKey(id), { name });
      return entry;
    },
    enabled: id !== "",
  });
}

export function useCreateRegistryEntryMutation(): UseMutationResult<
  AdminCreateRegistryEntryMutationData,
  AdminCreateRegistryEntryMutationError,
  AdminCreateRegistryEntryMutationVariables
> {
  return useMutation({
    ...buildAdminCreateRegistryEntryMutation(redirectingClient),
    retry: false,
  });
}

export function useSaveRegistryEntryMutation(): UseMutationResult<
  AdminSaveRegistryEntryMutationData,
  AdminSaveRegistryEntryMutationError,
  AdminSaveRegistryEntryMutationVariables
> {
  return useMutation({
    ...buildAdminSaveRegistryEntryMutation(redirectingClient),
    retry: false,
  });
}

export function useSetRegistryEntryPublishedMutation(): UseMutationResult<
  AdminSetRegistryEntryPublishedMutationData,
  AdminSetRegistryEntryPublishedMutationError,
  AdminSetRegistryEntryPublishedMutationVariables
> {
  return useMutation({
    ...buildAdminSetRegistryEntryPublishedMutation(redirectingClient),
    retry: false,
  });
}

export function registryEntriesQuery(
  params: AdminListRegistryEntriesRequest,
): ReturnType<typeof createRegistryEntriesQuery> {
  return createRegistryEntriesQuery(params);
}

export function registryEntryQuery(
  id: string,
): ReturnType<typeof createRegistryEntryQuery> {
  return createRegistryEntryQuery(id);
}

function createRegistryOktaCandidatesQuery(id: string) {
  const generated = buildAdminGetRegistryOktaCandidatesQuery(
    redirectingClient,
    { id },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    enabled: id !== "",
  });
}

export function registryOktaCandidatesQuery(
  id: string,
): ReturnType<typeof createRegistryOktaCandidatesQuery> {
  return createRegistryOktaCandidatesQuery(id);
}

function createRegistryOktaUnmappedQuery() {
  const generated = buildAdminListRegistryOktaUnmappedQuery(redirectingClient);
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

export function registryOktaUnmappedQuery(): ReturnType<
  typeof createRegistryOktaUnmappedQuery
> {
  return createRegistryOktaUnmappedQuery();
}

const generatedRepairInferenceKeyMutation =
  buildAdminRepairInferenceKeyMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

export function repairInferenceKey(
  request: RepairInferenceKeyRequestBody,
): Promise<AdminInferenceKeyRepairResult> {
  return redirecting(
    generatedRepairInferenceKeyMutation.mutationFn({ request }),
  );
}

export function inferenceKeysQuery(
  organizationID: string,
): UseQueryOptions<AdminInferenceKey[]> {
  const generated = buildAdminGetInferenceKeysQuery(
    redirectingClient,
    { organizationId: organizationID },
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
  });
}

export function tailscaleOAuthMigrationQuery(): UseQueryOptions<AdminTailscaleOAuthMigrationOrganizations> {
  const generated = buildAdminListTailscaleOAuthMigrationQuery(
    redirectingClient,
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
  });
}

const generatedRunTailscaleOAuthMigrationStepMutation =
  buildAdminRunTailscaleOAuthMigrationStepMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

export function runTailscaleOAuthMigrationStep(
  organizationID: string,
  step: TailscaleOAuthMigrationStep,
): Promise<AdminTailscaleOAuthMigrationOrganization> {
  return redirecting(
    generatedRunTailscaleOAuthMigrationStepMutation.mutationFn({
      request: { organizationId: organizationID, step },
    }),
  );
}

export function secretBackfillsQuery(): UseQueryOptions<AdminSecretBackfills> {
  const generated = buildAdminGetSecretBackfillsQuery(redirectingClient, {
    retries: { strategy: "none" },
  });
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
  });
}

// A dry run of the daily idle API key revocation. It revokes nothing.
export function idleApiKeyRevocationPreviewQuery(): UseQueryOptions<AdminIdleAPIKeyRevocationPreview> {
  const generated = buildAdminPreviewIdleAPIKeyRevocationQuery(
    redirectingClient,
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
  });
}

const generatedRunIdleAPIKeyRevocationMutation =
  buildAdminRunIdleAPIKeyRevocationMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

// Starts the scheduled run now. The server refuses while a run is in progress.
export function runIdleApiKeyRevocation(): Promise<AdminIdleAPIKeyRevocationRun> {
  return redirecting(generatedRunIdleAPIKeyRevocationMutation.mutationFn({}));
}

const generatedRunMarketplaceTokenBackfillMutation =
  buildAdminRunMarketplaceTokenBackfillMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

// The server refuses the run when its platform key fingerprint is not the one
// the operator checked. Without an organization ID, the run covers every
// organization.
export function runMarketplaceTokenBackfill(
  platformKeyFingerprint: string,
  organizationId?: string,
): Promise<AdminMarketplaceTokenBackfill> {
  return redirecting(
    generatedRunMarketplaceTokenBackfillMutation.mutationFn({
      request: { platformKeyFingerprint, organizationId },
    }),
  );
}

const generatedRunRunnerKeyOrganizationBackfillMutation =
  buildAdminRunRunnerKeyOrganizationBackfillMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

// Without an organization ID, the run covers every organization.
export function runRunnerKeyOrganizationBackfill(
  organizationId?: string,
): Promise<AdminRunnerKeyOrganizationBackfill> {
  return redirecting(
    generatedRunRunnerKeyOrganizationBackfillMutation.mutationFn({
      request: { organizationId },
    }),
  );
}

function createRegistryPromotionCandidatesQuery(
  params: AdminListRegistryPromotionCandidatesRequest,
) {
  const generated = buildAdminListRegistryPromotionCandidatesQuery(
    redirectingClient,
    { ...params, status: params.status ?? "active" },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
  });
}

function createRegistryPromotionCandidateQuery(
  params: GetRegistryPromotionCandidateRequestBody,
) {
  const generated = buildAdminGetRegistryPromotionCandidateMutation(
    redirectingClient,
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    queryKey: ["registryPromotionCandidate", params],
    queryFn: ({ signal }) =>
      redirecting(
        generated.mutationFn({
          request: params,
          options: { fetchOptions: { signal } },
        }),
      ),
    retry: false,
    refetchOnWindowFocus: false,
  });
}

export function usePromoteRegistryCandidateMutation(): UseMutationResult<
  AdminPromoteRegistryCandidateMutationData,
  AdminPromoteRegistryCandidateMutationError,
  AdminPromoteRegistryCandidateMutationVariables
> {
  return useMutation({
    ...buildAdminPromoteRegistryCandidateMutation(redirectingClient, {
      retries: { strategy: "none" },
    }),
    retry: false,
  });
}

export function registryPromotionCandidatesQuery(
  params: AdminListRegistryPromotionCandidatesRequest,
): ReturnType<typeof createRegistryPromotionCandidatesQuery> {
  return createRegistryPromotionCandidatesQuery(params);
}
export function registryPromotionCandidateQuery(
  params: GetRegistryPromotionCandidateRequestBody,
): ReturnType<typeof createRegistryPromotionCandidateQuery> {
  return createRegistryPromotionCandidateQuery(params);
}

export function useRetryRegistryPromotionDocsMutation(): UseMutationResult<
  AdminRetryRegistryPromotionDocsMutationData,
  AdminRetryRegistryPromotionDocsMutationError,
  AdminRetryRegistryPromotionDocsMutationVariables
> {
  return useMutation({
    ...buildAdminRetryRegistryPromotionDocsMutation(redirectingClient, {
      retries: { strategy: "none" },
    }),
    retry: false,
  });
}

export function useCurateRegistryPromotionCandidateMutation(): UseMutationResult<
  AdminCurateRegistryPromotionCandidateMutationData,
  AdminCurateRegistryPromotionCandidateMutationError,
  AdminCurateRegistryPromotionCandidateMutationVariables
> {
  return useMutation({
    ...buildAdminCurateRegistryPromotionCandidateMutation(redirectingClient, {
      retries: { strategy: "none" },
    }),
    retry: false,
  });
}
export function organizationEncryptionQuery(
  organizationID: string,
): UseQueryOptions<AdminOrganizationEncryption> {
  const generated = buildAdminGetOrganizationEncryptionQuery(
    redirectingClient,
    { organizationId: organizationID },
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
  });
}

export function organizationEncryptionTransitionsQuery(
  request: AdminListOrganizationEncryptionTransitionsRequest,
): UseQueryOptions<AdminOrganizationEncryptionTransitionList> {
  const generated = buildAdminListOrganizationEncryptionTransitionsQuery(
    redirectingClient,
    request,
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
  });
}

// The query key every organization encryption list shares, for invalidating
// all of them after a change, whatever their filters.
export const organizationEncryptionTransitionsKeyPrefix =
  buildAdminListOrganizationEncryptionTransitionsQuery(
    redirectingClient,
    {},
  ).queryKey.slice(0, 3);

const generatedEnrollOrganizationEncryptionMutation =
  buildAdminEnrollOrganizationEncryptionMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

export function enrollOrganizationEncryption(
  organizationID: string,
  useCase: string,
): Promise<AdminOrganizationEncryptionUseCase> {
  return redirecting(
    generatedEnrollOrganizationEncryptionMutation.mutationFn({
      request: { organizationId: organizationID, useCase },
    }),
  );
}

const generatedRollbackOrganizationEncryptionMutation =
  buildAdminRollbackOrganizationEncryptionMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

export function rollbackOrganizationEncryption(
  organizationID: string,
  useCase: string,
): Promise<AdminOrganizationEncryptionUseCase> {
  return redirecting(
    generatedRollbackOrganizationEncryptionMutation.mutationFn({
      request: { organizationId: organizationID, useCase },
    }),
  );
}

const generatedRunOrganizationEncryptionMutation =
  buildAdminRunOrganizationEncryptionMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

export function runOrganizationEncryption(
  organizationID: string,
  useCase: string,
): Promise<AdminOrganizationEncryptionUseCase> {
  return redirecting(
    generatedRunOrganizationEncryptionMutation.mutationFn({
      request: { organizationId: organizationID, useCase },
    }),
  );
}

const generatedFinalizeOrganizationEncryptionMutation =
  buildAdminFinalizeOrganizationEncryptionMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

export function finalizeOrganizationEncryption(request: {
  organizationID: string;
  useCase: string;
  confirmation: string;
  acknowledgedUnreadableValues: number;
}): Promise<AdminOrganizationEncryptionFinalizeResult> {
  return redirecting(
    generatedFinalizeOrganizationEncryptionMutation.mutationFn({
      request: {
        organizationId: request.organizationID,
        useCase: request.useCase,
        confirmation: request.confirmation,
        acknowledgedUnreadableValues: request.acknowledgedUnreadableValues,
      },
    }),
  );
}

// These sit apart from the organization writes above: neither call answers
// with an organization record. The first is a read-only lookup, the second a
// batch outcome.
const resolveOrganizationsMutation =
  buildAdminResolveOrganizationsMutation(redirectingClient);
const bulkDisableOrganizationsMutation =
  buildAdminBulkDisableOrganizationsMutation(redirectingClient);

// Looks organizations up by id and slug. A POST because a list can carry a
// thousand identifiers, but it writes nothing.
export function resolveOrganizations(
  request: ResolveOrganizationsRequestBody,
): Promise<AdminResolveOrganizationsResult> {
  return redirecting(resolveOrganizationsMutation.mutationFn({ request }));
}

// `missingIds` names what was not written. A caller that drops it reports the
// batch as having done more than it did.
export function bulkDisableOrganizations(
  request: BulkDisableOrganizationsRequestBody,
): Promise<AdminBulkDisableOrganizationsResult> {
  return redirecting(bulkDisableOrganizationsMutation.mutationFn({ request }));
}

export async function applyPluginRepositoryMigrations(
  entries: AdminPluginRepositoryMigrationEntry[],
  dryRun: boolean,
): Promise<AdminPluginRepositoryMigrationOutcome[]> {
  const { items } = await redirecting(
    unwrapAsync(
      adminApplyPluginRepositoryMigrations(
        redirectingClient,
        { entries, dryRun },
        { retries: { strategy: "none" } },
      ),
    ),
  );
  return items;
}

// Pass replaceRepositoryId, the currently bound repository ID, to retire that
// binding and replace it with a new repository.
export function reprovisionPluginRepository(
  projectId: string,
  reason: string,
  replaceRepositoryId?: string,
): Promise<AdminPluginRepositoryReprovisionResult> {
  return redirecting(
    unwrapAsync(
      adminReprovisionPluginRepository(
        redirectingClient,
        { projectId, reason, replaceRepositoryId },
        { retries: { strategy: "none" } },
      ),
    ),
  );
}

// A decision is final, so a retry after a lost response would only meet the
// conflict the first attempt caused.
export function decideCIMDClientCandidate(
  request: DecideCIMDClientCandidateRequestBody,
): Promise<AdminCIMDClientCandidateDetail> {
  return redirecting(
    unwrapAsync(
      adminDecideCIMDClientCandidate(redirectingClient, request, {
        retries: { strategy: "none" },
      }),
    ),
  );
}

// Catalog writes are not retried: a create or delete retried after a lost
// response meets the conflict the first attempt caused.
const NO_RETRY = { retries: { strategy: "none" } } as const;

export function createAIProduct(
  request: CreateAIProductRequestBody,
): Promise<AdminAIProduct> {
  return redirecting(
    unwrapAsync(adminCreateAIProduct(redirectingClient, request, NO_RETRY)),
  );
}

export function updateAIProduct(
  request: UpdateAIProductRequestBody,
): Promise<AdminAIProduct> {
  return redirecting(
    unwrapAsync(adminUpdateAIProduct(redirectingClient, request, NO_RETRY)),
  );
}

export function deleteAIProduct(id: string): Promise<AdminAIProduct> {
  return redirecting(
    unwrapAsync(adminDeleteAIProduct(redirectingClient, { id }, NO_RETRY)),
  );
}

export function restoreAIProduct(id: string): Promise<AdminAIProduct> {
  return redirecting(
    unwrapAsync(adminRestoreAIProduct(redirectingClient, { id }, NO_RETRY)),
  );
}

export function createAIProductDocument(
  request: CreateAIProductDocumentRequestBody,
): Promise<AdminAIProduct> {
  return redirecting(
    unwrapAsync(
      adminCreateAIProductDocument(redirectingClient, request, NO_RETRY),
    ),
  );
}

export function setAIProductDocumentEnabled(
  id: string,
  enabled: boolean,
): Promise<AdminAIProduct> {
  return redirecting(
    unwrapAsync(
      adminSetAIProductDocumentEnabled(
        redirectingClient,
        { id, enabled },
        NO_RETRY,
      ),
    ),
  );
}

export function deleteAIProductDocument(id: string): Promise<AdminAIProduct> {
  return redirecting(
    unwrapAsync(
      adminDeleteAIProductDocument(redirectingClient, { id }, NO_RETRY),
    ),
  );
}

// The same staff member repeating an approval gets it back, so a lost response
// is safe to retry by hand; the client does not retry on its own.
export function approveCIMDClientCandidate(
  request: ApproveCIMDClientCandidateRequestBody,
): Promise<AdminCIMDClientCandidateDetail> {
  return redirecting(
    unwrapAsync(
      adminApproveCIMDClientCandidate(redirectingClient, request, NO_RETRY),
    ),
  );
}

export function reverifyAIProductDocument(
  id: string,
): Promise<AdminAIProductDocumentCheck> {
  return redirecting(
    unwrapAsync(
      adminReverifyAIProductDocument(redirectingClient, { id }, NO_RETRY),
    ),
  );
}

/** A DCR admission mode change: one exact MCP sign-in, or every MCP sign-in in the organization when `issuerId` is absent. */
export type DcrAdmissionChangeRequest = {
  organizationId: string;
  issuerId?: string | undefined;
  dcrMode: "enabled" | "disabled";
};

export function organizationDcrUsageQuery(
  organizationID: string,
): UseQueryOptions<AdminDcrUsageReport> {
  const generated = buildAdminGetOrganizationDcrUsageQuery(
    redirectingClient,
    { organizationId: organizationID },
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
  });
}

// The query key every DCR usage report shares, for invalidating them after a
// change.
export const organizationDcrUsageKeyPrefix =
  buildAdminGetOrganizationDcrUsageQuery(redirectingClient, {
    organizationId: "",
  }).queryKey.slice(0, 3);

export function dcrAdmissionPreviewQuery(
  request: DcrAdmissionChangeRequest,
): UseQueryOptions<AdminDcrAdmissionChange> {
  const generated = buildAdminPreviewDcrAdmissionChangeQuery(
    redirectingClient,
    request,
    { retries: { strategy: "none" } },
  );
  return queryOptions({
    ...generated,
    queryFn: (context) => redirecting(generated.queryFn(context)),
    retry: false,
    // A preview is a snapshot to confirm against: it is read fresh when the
    // dialog opens and then held, so returning to the tab or reconnecting
    // cannot swap the fingerprint being confirmed for one staff never saw.
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
}

const generatedSetDcrAdmissionModeMutation =
  buildAdminSetDcrAdmissionModeMutation(redirectingClient, {
    retries: { strategy: "none" },
  });

export function setDcrAdmissionMode(
  request: DcrAdmissionChangeRequest,
  expectedFingerprint: string,
): Promise<AdminDcrAdmissionChange> {
  return redirecting(
    generatedSetDcrAdmissionModeMutation.mutationFn({
      request: { ...request, expectedFingerprint },
    }),
  );
}
