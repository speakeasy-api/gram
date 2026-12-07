import {
  PAGE_FETCH_LIMIT,
  useDrainedPages,
} from "@/components/sessions/useDrainedPages";
import { useOrganization, useProject } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { useConnectionHealthFlag } from "@/pages/mcp-sessions/connection-health/flag";
import { providerScopeLabel } from "@/pages/mcp-sessions/providers";
import { scrollWithinPage } from "@/lib/scroll-within-page";
import { useRoutes } from "@/routes";
import {
  buildUserSessionIssuersInfiniteQuery,
  type UserSessionIssuersPageParams,
} from "@gram/client/react-query/userSessionIssuers.js";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useMemo, useRef } from "react";
import { useLocation, useNavigate } from "react-router";
import { SHORTCUT_RANK_OFFSET } from "../ranker";
import type { LauncherCandidate } from "./types";

const redirectHostsAnchor = "allowed-redirect-hosts";

// Names the Allowed redirect hosts section is searched by.
const redirectHostsSectionNames = [
  "allowed redirect hosts",
  "redirect allowlist",
  "mcp sign-in settings",
];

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
  // Read at selection time: the hash scroll on Settings only runs when the
  // hash changes, so a repeat selection from the same URL scrolls here.
  const location = useLocation();
  const currentHref = useRef("");
  currentHref.current = location.pathname + location.hash;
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
          // Single words: the MCP Sign-in and authentication provider
          // pages keep their exact names, so typing one opens the page.
          "issuer",
          "authentication",
          "provider",
          "mcp",
          "sign",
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
            // The provider's slug finds this section together with any of
            // its names; its ID stays with the provider row, which an exact
            // lookup should open. Each name is also qualified by the slug in
            // both orders, so the named provider's shortcut wins over one
            // whose slug shares its words ("acme" and "acme-server").
            keywords: [
              issuer.slug,
              ...redirectHostsSectionNames.flatMap((name) => [
                name,
                `${issuer.slug} ${name}`,
                `${name} ${issuer.slug}`,
                `${name} for ${issuer.slug}`,
              ]),
            ],
            rankOffset: SHORTCUT_RANK_OFFSET,
            verbs: ["open"],
            icon: "settings",
            group: "MCP Sign-ins",
            run: () => {
              const href = `${provider.settings.href(issuer.id)}#${redirectHostsAnchor}`;
              const section = document.getElementById(redirectHostsAnchor);
              if (section && currentHref.current === href) {
                scrollWithinPage(section);
                return;
              }
              void navigate(href);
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
