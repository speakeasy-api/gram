import {
  DETAIL_HEADER_CONTROL_BUTTON,
  DetailFrame,
  DetailHeaderControls,
  DetailHeaderLayout,
  DetailHeaderTitle,
  DetailHeaderTitleSkeleton,
  type DetailFrameTab,
  type DetailHeaderControlRow,
} from "@/components/detail/detail-frame";
import { SettingsLayout } from "@/components/detail/settings-layout";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { RequireScope } from "@/components/require-scope";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { Text } from "@/components/ui/Text";
import { useProject } from "@/contexts/Auth";
import { useScrollToSettingsHash } from "@/hooks/useScrollToSettingsHash";
import { useTabScrollReset } from "@/hooks/useTabScrollReset";
import { activeDetailTab } from "@/lib/detail-tabs";
import { splitIntoUnit } from "@/pages/mcp/x/tabs/settings/sections/authentication/sessionSettings";
import { AllowedRedirectHostsSection } from "@/pages/user-session-issuers/AllowedRedirectHostsSection";
import { ClientAccessSection } from "@/pages/user-session-issuers/ClientAccessSection";
import { EnterpriseManagedAuthSection } from "@/pages/user-session-issuers/EnterpriseManagedAuthSection";
import { SessionLengthSection } from "@/pages/user-session-issuers/SessionLengthSection";
import {
  ActionsSection,
  AdvancedSection,
  McpServersSection,
} from "@/pages/user-session-issuers/UserSessionIssuerDetail";
import { useRoutes } from "@/routes";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useOrganizationUserSessionIssuer } from "@gram/client/react-query/organizationUserSessionIssuer.js";
import { ChevronRight } from "lucide-react";
import { useEffect } from "react";
import {
  Link,
  Navigate,
  useLocation,
  useNavigate,
  useParams,
} from "react-router";
import { ConnectionsTab } from "./ConnectionsTab";
import { ConnectionsViews } from "./connection-health/ConnectionsViews";
import { useConnectionHealthFlag } from "./connection-health/flag";
import { OverviewTab } from "./connection-health/OverviewTab";
import { ProviderPicker, ProviderSwitcher } from "./ProviderPicker";
import {
  clientAccessLabel,
  HEALTH_PROVIDER_SEGMENTS,
  PROVIDER_TABS,
  type HealthProviderSegment,
  useLastProvider,
  useProjectProviders,
  type ProviderTab,
} from "./providers";

const TAB_TITLES: Record<ProviderTab | "overview", string> = {
  overview: "Overview",
  connections: "Connections",
  "mcp-servers": "MCP servers",
  settings: "Settings",
};

/** The provider's settings areas, in page order. */
const SETTINGS_AREAS = {
  sessions: { id: "provider-sessions", title: "Sessions" },
  clientAccess: { id: "provider-client-access", title: "Client access" },
  redirectHosts: {
    id: "provider-redirect-hosts",
    title: "Allowed redirect hosts",
  },
  ema: {
    id: "provider-enterprise-managed-auth",
    title: "Enterprise Managed Auth",
  },
  advanced: { id: "provider-advanced", title: "Advanced" },
  danger: { id: "provider-danger-zone", title: "Danger zone" },
} as const;

/** Areas and the sections a link may name directly. */
const SCROLLABLE_SETTINGS_IDS = [
  ...Object.values(SETTINGS_AREAS).map((area) => area.id),
  "session-length",
  "client-access",
  "allowed-redirect-hosts",
];

/**
 * `/mcp-sessions/:issuerId/*`: one MCP sign-in, picked in
 * the header, with its connections, the MCP servers that use it, and how
 * sign-in through it works.
 */
export default function McpSessionsProvider(): JSX.Element {
  const project = useProject();
  // Gate the reads too, as the single list was: nothing below loads for a
  // viewer who can't read the project.
  return (
    <RequireScope scope="project:read" resourceId={project.id} level="page">
      <ProviderPage />
    </RequireScope>
  );
}

function ProviderPage(): JSX.Element {
  const routes = useRoutes();
  const project = useProject();
  const navigate = useNavigate();
  const { pathname, search } = useLocation();
  const { issuerId = "" } = useParams<{ issuerId: string }>();
  const { providers, isLoading } = useProjectProviders();
  const [, rememberProvider] = useLastProvider();
  const health = useConnectionHealthFlag();
  const healthOn = health === "on";
  const segment = activeDetailTab(pathname, HEALTH_PROVIDER_SEGMENTS);
  const isHealthSegment =
    segment === "overview" || segment === "connection-logs";
  const activeTab = segment === "connection-logs" ? "connections" : segment;
  const provider = providers.find((p) => p.id === issuerId);
  // The frame owns the scroll container; a tab change starts at the top.
  const contentRef = useTabScrollReset(segment);

  const tabHref = (tab: HealthProviderSegment, id: string = issuerId) => {
    switch (tab) {
      case "overview":
        return routes.mcpSessions.provider.overview.href(id);
      case "connections":
        return routes.mcpSessions.provider.connections.href(id);
      case "connection-logs":
        return routes.mcpSessions.provider.connectionLogs.href(id);
      case "mcp-servers":
        return routes.mcpSessions.provider.mcpServers.href(id);
      case "settings":
        return routes.mcpSessions.provider.settings.href(id);
    }
  };

  // Opening a provider, by the picker or a link, makes it the one the page
  // opens on next time.
  useEffect(() => {
    if (provider) rememberProvider(provider.id);
  }, [provider, rememberProvider]);

  // Wait for the flag before choosing where a bare or flagged URL lands.
  if (health === "pending" && (!segment || isHealthSegment)) return <></>;
  if (!segment)
    return (
      <Navigate
        to={`${tabHref(healthOn && !search ? "overview" : "connections")}${search}`}
        replace
      />
    );
  if (isHealthSegment && !healthOn)
    return <Navigate to={`${tabHref("connections")}${search}`} replace />;
  // A provider this project can't use, or one since consolidated away:
  // the index picks another.
  if (!isLoading && !provider) {
    return <Navigate to={routes.mcpSessions.href()} replace />;
  }

  const tabs: DetailFrameTab[] = (
    healthOn ? (["overview", ...PROVIDER_TABS] as const) : PROVIDER_TABS
  ).map((tab) => ({
    key: tab,
    title: TAB_TITLES[tab],
    href: tabHref(tab === "connections" && healthOn ? "connection-logs" : tab),
  }));

  // Same tab, other provider; the query's filters (a person, a status)
  // still apply.
  const switchProvider = (next: UserSessionIssuer) =>
    void navigate(`${tabHref(segment, next.id)}${search}`);

  return (
    <DetailFrame
      breadcrumbs={{ substitutions: {} }}
      tabsLabel="MCP sign-in sections"
      tabs={tabs}
      activeTab={activeTab}
      contentRef={contentRef}
      tabsAside={
        healthOn && provider ? (
          <ProviderSwitcher
            current={provider}
            providers={providers}
            onSelect={switchProvider}
          />
        ) : undefined
      }
      header={
        healthOn ? undefined : (
          <DetailHeaderLayout
            title={
              provider ? (
                <DetailHeaderTitle
                  eyebrow="MCP sign-in"
                  name={
                    <ProviderPicker
                      current={provider}
                      providers={providers}
                      onSelect={switchProvider}
                    />
                  }
                />
              ) : (
                <DetailHeaderTitleSkeleton icon={false} />
              )
            }
            controls={
              provider ? (
                <ProviderHeaderControls
                  provider={provider}
                  settingsHref={tabHref("settings")}
                />
              ) : null
            }
          />
        )
      }
    >
      {/* Keyed, so switching project or provider starts each tab afresh:
          a search for one project's connections never carries over. */}
      <div key={`${project.id}:${issuerId}`} className="contents">
        {healthOn && provider ? (
          <h1 className="sr-only">{provider.slug}</h1>
        ) : null}
        {segment === "overview" ? (
          provider ? (
            <OverviewTab provider={provider} />
          ) : (
            <SkeletonTable label="Loading Overview" />
          )
        ) : segment === "connection-logs" ? (
          <ConnectionsViews view="logs" providerId={issuerId} />
        ) : activeTab === "connections" ? (
          healthOn ? (
            <ConnectionsViews view="sessions" providerId={issuerId} />
          ) : (
            <ConnectionsTab providerId={issuerId} />
          )
        ) : activeTab === "mcp-servers" ? (
          <ProviderMcpServersTab issuerId={issuerId} />
        ) : (
          <ProviderSettingsTab issuerId={issuerId} />
        )}
      </div>
    </DetailFrame>
  );
}

/** How sign-in through the provider is set up, each linking to its setting. */
function ProviderHeaderControls({
  provider,
  settingsHref,
}: {
  provider: UserSessionIssuer;
  settingsHref: string;
}): JSX.Element {
  const duration = splitIntoUnit(provider.sessionDurationHours);
  const rows: DetailHeaderControlRow[] = [
    {
      key: "session-length",
      label: "Session length",
      control: (
        <HeaderSettingLink
          href={`${settingsHref}#session-length`}
          label={`${duration.number} ${duration.unit}${duration.number === 1 ? "" : "s"}`}
          setting="session length"
        />
      ),
    },
    {
      key: "client-access",
      label: "Client access",
      control: (
        <HeaderSettingLink
          href={`${settingsHref}#client-access`}
          label={clientAccessLabel(provider.clientIdMetadataAdmissionMode)}
          setting="client access"
        />
      ),
    },
  ];
  return <DetailHeaderControls rows={rows} />;
}

function HeaderSettingLink({
  href,
  label,
  setting,
}: {
  href: string;
  label: string;
  setting: string;
}): JSX.Element {
  return (
    <Link
      to={href}
      aria-label={`${label}. Change ${setting} in Settings`}
      className={DETAIL_HEADER_CONTROL_BUTTON}
    >
      <span className="min-w-0 flex-1 truncate text-left">{label}</span>
      <ChevronRight className="text-muted-foreground size-3.5 shrink-0" />
    </Link>
  );
}

/**
 * The organization's view of the provider, which Settings and MCP servers
 * read. Gated on the organization's scopes, as the provider page was.
 */
function useProviderDetail(
  issuerId: string,
  includeRegisteredRedirectClients?: boolean,
): {
  issuer: UserSessionIssuer | undefined;
  isPending: boolean;
  missing: boolean;
  error: unknown;
  isFetching: boolean;
  refetch: () => void;
} {
  const query = useOrganizationUserSessionIssuer(
    { id: issuerId, includeRegisteredRedirectClients },
    undefined,
    { throwOnError: false, retry: false },
  );
  return {
    issuer: query.data,
    isPending: query.isPending,
    missing: query.isError && !query.data,
    error: query.error,
    isFetching: query.isFetching,
    refetch: () => void query.refetch(),
  };
}

function ProviderUnavailable({ error }: { error: unknown }): JSX.Element {
  const notFound = error instanceof GramError && error.statusCode === 404;
  return (
    <InlineEmptyState
      icon="triangle-alert"
      heading={
        notFound ? "MCP sign-in not found" : "Couldn't load this MCP sign-in"
      }
      description={
        notFound
          ? "It may have been consolidated into another one or removed."
          : "Reload the page to try again."
      }
    />
  );
}

/** The provider is the organization's; reading more of it needs its scopes. */
function OrganizationAccessNeeded({ what }: { what: string }): JSX.Element {
  return (
    <InlineEmptyState
      icon="lock"
      heading="Organization access needed"
      description={`Ask an organization admin for read access to see ${what}.`}
    />
  );
}

function ProviderMcpServersTab({
  issuerId,
}: {
  issuerId: string;
}): JSX.Element {
  return (
    <RequireScope
      scope={["org:read", "org:admin"]}
      level="section"
      fallback={<OrganizationAccessNeeded what="the MCP servers using it" />}
    >
      <ProviderMcpServers issuerId={issuerId} />
    </RequireScope>
  );
}

function ProviderMcpServers({ issuerId }: { issuerId: string }): JSX.Element {
  const { issuer, isPending, missing, error } = useProviderDetail(issuerId);
  const health = useConnectionHealthFlag();
  if (isPending) return <SkeletonTable label="Loading MCP servers" />;
  if (missing || !issuer) return <ProviderUnavailable error={error} />;
  return (
    <div className="space-y-4">
      <Text muted small className="max-w-2xl">
        Every MCP server and gateway that uses this MCP sign-in. Changes to its
        settings apply to all of them.
      </Text>
      <McpServersSection
        issuer={issuer}
        titled={false}
        linkRows={health === "on"}
      />
    </div>
  );
}

function ProviderSettingsTab({ issuerId }: { issuerId: string }): JSX.Element {
  return (
    <RequireScope
      scope={["org:read", "org:admin"]}
      level="section"
      fallback={<OrganizationAccessNeeded what="its settings" />}
    >
      <ProviderSettings issuerId={issuerId} />
    </RequireScope>
  );
}

function ProviderSettings({ issuerId }: { issuerId: string }): JSX.Element {
  const project = useProject();
  const routes = useRoutes();
  const { issuer, isPending, missing, error, isFetching, refetch } =
    useProviderDetail(issuerId, true);
  // Header links and old bookmarks land on a section or an area.
  useScrollToSettingsHash(SCROLLABLE_SETTINGS_IDS, !!issuer);
  if (isPending) return <SkeletonTable label="Loading settings" />;
  if (missing || !issuer) return <ProviderUnavailable error={error} />;

  return (
    <SettingsLayout
      indexPosition="end"
      groups={[
        {
          ...SETTINGS_AREAS.sessions,
          content: (
            <SessionLengthSection
              issuer={issuer}
              editableProjectId={project.id}
            />
          ),
        },
        {
          ...SETTINGS_AREAS.clientAccess,
          content: (
            <ClientAccessSection
              issuer={issuer}
              editableProjectId={project.id}
            />
          ),
        },
        {
          ...SETTINGS_AREAS.redirectHosts,
          indexBadge: "New",
          content: (
            <AllowedRedirectHostsSection
              key={issuer.id}
              issuer={issuer}
              editableProjectId={project.id}
              registeredClients={
                error ? undefined : issuer.registeredRedirectClients
              }
              inventoryLoading={isFetching}
              retryInventory={error ? refetch : undefined}
            />
          ),
        },
        {
          ...SETTINGS_AREAS.ema,
          content: <EnterpriseManagedAuthSection issuer={issuer} />,
        },
        {
          ...SETTINGS_AREAS.advanced,
          content: <AdvancedSection issuer={issuer} />,
        },
        {
          ...SETTINGS_AREAS.danger,
          content: (
            <ActionsSection
              issuer={issuer}
              // Consolidating removes this provider; open the one that took
              // its place.
              detailHref={routes.mcpSessions.provider.settings.href}
            />
          ),
        },
      ]}
    />
  );
}
