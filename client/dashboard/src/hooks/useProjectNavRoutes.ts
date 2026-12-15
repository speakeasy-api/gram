import { useMemo } from "react";
import { useNavigate } from "react-router";
import { useOrganization, useProject } from "@/contexts/Auth";
import { orgAdminReadScope } from "@/lib/demo";
import { useFeatureFlag } from "@/hooks/useFeatureFlag";
import { FEATURE_FLAGS } from "@/lib/featureFlags";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { AppRoute } from "@/routes";
import { useRoutes } from "@/routes";
import {
  useAssistantsAvailable,
  useProjectAssistantAvailable,
} from "./useAssistantsAvailability";
import { useProductFeatures } from "@gram/client/react-query/productFeatures.js";

/** A project nav page plus the scopes that grant access to it. */
export interface ProjectNavRoute {
  route: AppRoute;
  /**
   * Scopes that grant access — the user needs ANY one of them. Mirrors the
   * per-item `scope` props on `app-sidebar.tsx`'s `ScopeGatedNavItem`s so the
   * command palette gates the same pages the sidebar does. Keep these in sync
   * with the sidebar when scopes change there. An empty array means the page
   * uses server-side ownership authorization and needs no navigation scope.
   */
  scope: Scope[];
  /** Resource selected for this route's scope check, when applicable. */
  resourceId?: string;
  /** Project the route's resources belong to, for project-wide grants. */
  projectId?: string;
}

/**
 * The ordered set of project pages shown in the left sidebar nav.
 *
 * Single source of truth shared by the sidebar (`AppSidebar`) and the command
 * palette so the two never drift — the palette only lists pages a user can
 * actually reach from the nav, in the same order, behind the same scopes.
 * Honors the remaining feature flags that control navigation.
 *
 * The returned array is memoized so consumers can safely use it as a `useEffect`
 * dependency without re-running every render (this hook feeds the command
 * palette's action-registration effect in `App.tsx`).
 */
export function useProjectNavRoutes(): ProjectNavRoute[] {
  const routes = useRoutes();
  const navigate = useNavigate();
  const { id: projectId } = useProject();
  const organization = useOrganization();
  const productFeatures = useProductFeatures(
    { organizationId: organization.id },
    undefined,
    { throwOnError: false },
  );
  const isSignalsIntelligenceEnabled =
    productFeatures.isSuccess &&
    productFeatures.data.signalsIntelligenceEnabled === true;
  // Assistants are off for the whole deployment when its runtime is disabled;
  // the pages stay hidden until that is confirmed either way.
  const isAssistantsAvailable = useAssistantsAvailable();
  // The Project Assistant page has nothing to show where no Project Assistant
  // can run, such as the read-only demo.
  const isProjectAssistantAvailable = useProjectAssistantAvailable();
  const channelsFlag = useFeatureFlag(FEATURE_FLAGS.channels);
  const exploreFlag = useFeatureFlag(FEATURE_FLAGS.explore);
  const orgMemoryFlag = useFeatureFlag(FEATURE_FLAGS.orgMemory);
  const intentPoliciesFlag = useFeatureFlag(FEATURE_FLAGS.intentPolicies);

  // Explore is opt-in while it is dogfooded: the flag is released to the
  // organizations trying it, and everyone else never sees the page.
  const isChannelsEnabled = channelsFlag.status === "enabled";
  const isExploreEnabled = exploreFlag.status === "enabled";
  const isOrgMemoryEnabled = orgMemoryFlag.status === "enabled";
  const isIntentPoliciesEnabled = intentPoliciesFlag.status === "enabled";

  return useMemo<ProjectNavRoute[]>(() => {
    // The demo reads these pages with org:demo_admin_read; elsewhere they
    // need org:admin, as their pages do.
    const adminRead = orgAdminReadScope(organization.slug);
    const read: Scope[] = ["project:read"];
    const readWrite: Scope[] = ["project:read", "project:write"];
    // Observe navigation stays visible to project readers. The Identities
    // roster uses that scope; identity detail resolution separately requires
    // org:read, and the remaining Observe pages render an org-admin notice.
    // Tool Logs included: without log:read on the project it shows the
    // member's own sessions and agents, so the page is reachable by all.
    const observe: Scope[] = ["project:read"];
    return [
      { route: routes.home, scope: read },
      ...(isProjectAssistantAvailable
        ? [
            {
              route: routes.chat,
              scope: ["assistant:read"] as Scope[],
              projectId,
            },
          ]
        : []),
      // Two rosters, two entries: a person arrives from the identity
      // provider, an agent is registered here. The bare identities URL
      // redirects to the people.
      { route: routes.identities.people, scope: observe },
      { route: routes.identities.agents, scope: observe },
      {
        route: routes.mcpSessions,
        scope: read,
        resourceId: projectId,
      },
      {
        route: routes.remoteIdentityProviders,
        scope: ["org:read", "org:admin"],
      },
      { route: routes.deployments, scope: readWrite },
      { route: routes.mcp, scope: ["mcp:read", "mcp:write"] },
      ...(isAssistantsAvailable
        ? [
            {
              route: routes.assistants,
              scope: ["assistant:read"] as Scope[],
              projectId,
            },
          ]
        : []),
      {
        route: routes.skills,
        scope: ["skill:read"],
        resourceId: projectId,
      },
      { route: routes.plugins, scope: readWrite },
      { route: routes.environments, scope: readWrite },
      { route: routes.watchdog, scope: [adminRead] },
      { route: routes.riskEvents, scope: [adminRead] },
      { route: routes.policyCenter, scope: readWrite },
      {
        route: routes.shadowMCP,
        scope: [adminRead],
        resourceId: organization.id,
      },
      {
        route: {
          ...routes.shadowMCP,
          title: "AI Detections",
          url: `${routes.shadowMCP.url}?tab=ai`,
          keywords: ["shadow ai", "ai detections", "scan results"],
          href: () => `${routes.shadowMCP.href()}?tab=ai`,
          goTo: () => {
            void navigate(`${routes.shadowMCP.href()}?tab=ai`);
          },
        },
        scope: [adminRead],
        resourceId: organization.id,
      },
      {
        route: {
          ...routes.shadowMCP,
          title: "Scan Targets",
          url: `${routes.shadowMCP.url}?tab=targets`,
          keywords: ["shadow ai", "scan targets", "targets"],
          href: () => `${routes.shadowMCP.href()}?tab=targets`,
          goTo: () => {
            void navigate(`${routes.shadowMCP.href()}?tab=targets`);
          },
        },
        scope: [adminRead],
        resourceId: organization.id,
      },
      // Rollout-gated per person; the server enforces the same flag and chat RBAC.
      ...(isIntentPoliciesEnabled
        ? [{ route: routes.intentPolicies, scope: ["chat:read"] as Scope[] }]
        : []),
      { route: routes.costs, scope: observe },
      ...(isExploreEnabled
        ? [
            { route: routes.explore, scope: observe },
            { route: routes.dashboards, scope: observe },
          ]
        : []),
      { route: routes.insights, scope: observe },
      { route: routes.agentSessions, scope: observe },
      { route: routes.logs, scope: observe, resourceId: projectId },
      // Context group: each item is gated by its own flag/entitlement, and the
      // sidebar hides the group automatically when none are enabled. Keep
      // Channels discoverable for per-person exceptions (the project snapshot
      // authorizes effective access).
      ...(isChannelsEnabled
        ? [
            {
              route: routes.channels,
              scope: [] as Scope[],
              resourceId: projectId,
              projectId,
            },
          ]
        : []),
      ...(isSignalsIntelligenceEnabled
        ? [
            {
              route: routes.signalsIntelligence,
              scope: read,
              resourceId: projectId,
            },
          ]
        : []),
      ...(isOrgMemoryEnabled
        ? [{ route: routes.orgMemory, scope: observe }]
        : []),
      { route: routes.settings, scope: ["project:write"] },
    ];
  }, [
    routes,
    navigate,
    organization.id,
    projectId,
    isAssistantsAvailable,
    isProjectAssistantAvailable,
    isChannelsEnabled,
    isExploreEnabled,
    isOrgMemoryEnabled,
    isIntentPoliciesEnabled,
    isSignalsIntelligenceEnabled,
    organization.slug,
  ]);
}
