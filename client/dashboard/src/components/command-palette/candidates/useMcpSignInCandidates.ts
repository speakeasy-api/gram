import {
  PAGE_FETCH_LIMIT,
  useDrainedPages,
} from "@/components/sessions/useDrainedPages";
import { useOrganization, useProject } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { useConnectionHealthFlag } from "@/pages/mcp-sessions/connection-health/flag";
import { providerScopeLabel } from "@/pages/mcp-sessions/providers";
import { useRoutes } from "@/routes";
import {
  buildUserSessionIssuersInfiniteQuery,
  type UserSessionIssuersPageParams,
} from "@gram/client/react-query/userSessionIssuers.js";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useNavigate } from "react-router";
import type { LauncherCandidate } from "./types";

export function useMcpSignInCandidates({
  enabled,
  canReadSettings,
}: {
  enabled: boolean;
  canReadSettings: boolean;
}): LauncherCandidate[] {
  const organization = useOrganization();
  const project = useProject();
  const sdk = useSdkClient();
  const routes = useRoutes();
  const navigate = useNavigate();
  const health = useConnectionHealthFlag();
  const query = buildUserSessionIssuersInfiniteQuery(sdk, {
    gramProject: project.slug,
    limit: PAGE_FETCH_LIMIT,
  });
  const {
    data,
    fetchNextPage,
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
  } = useInfiniteQuery({
    ...query,
    queryKey: [...query.queryKey, organization.id, project.id],
    initialPageParam: undefined as UserSessionIssuersPageParams,
    getNextPageParam: (page) => page["~next"],
    enabled,
    retry: false,
    throwOnError: false,
  });
  useDrainedPages({
    enabled,
    pageCount: data?.pages.length ?? 0,
    fetchNextPage,
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
  });

  return useMemo(() => {
    if (!enabled) return [];
    const provider = routes.mcpSessions.provider;
    // When the flag is still resolving, the provider route picks its landing tab.
    const landing =
      health === "on"
        ? provider.overview
        : health === "off"
          ? provider.connections
          : provider;
    return (data?.pages ?? [])
      .flatMap((page) => page.result.items)
      .filter(
        (issuer) =>
          issuer.projectId === project.id ||
          (issuer.projectId === "" &&
            issuer.organizationId === organization.id),
      )
      .flatMap((issuer): LauncherCandidate[] => {
        const label = providerScopeLabel(issuer);
        const keywords = [
          issuer.slug,
          issuer.id,
          "issuer",
          "authentication provider",
          "mcp sign-in",
        ];
        const candidates: LauncherCandidate[] = [
          {
            id: `mcp-sign-in:${issuer.id}`,
            kind: "mcp_sign_in",
            title: issuer.slug,
            detail: `MCP sign-in · ${label}`,
            keywords,
            verbs: ["open"],
            icon: "users",
            group: "MCP Sign-ins",
            run: () => landing.goTo(issuer.id),
          },
        ];
        if (canReadSettings) {
          candidates.push({
            id: `mcp-sign-in:${issuer.id}:allowed-redirect-hosts`,
            kind: "page",
            title: "Allowed redirect hosts",
            detail: `${issuer.slug} · ${label}`,
            keywords: [
              ...keywords,
              "redirect allowlist",
              "mcp sign-in settings",
            ],
            verbs: ["open"],
            icon: "settings",
            group: "MCP Sign-ins",
            run: () => {
              void navigate(
                `${provider.settings.href(issuer.id)}#allowed-redirect-hosts`,
              );
            },
          });
        }
        return candidates;
      });
  }, [
    canReadSettings,
    data,
    enabled,
    health,
    navigate,
    organization.id,
    project.id,
    routes,
  ]);
}
