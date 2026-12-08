import { useFunctionsAvailable } from "@/hooks/useFunctionsAvailability";
import { InputDialog } from "@/components/input-dialog";
import { SettingsPage, SettingsSection } from "@/components/page-templates";
import { Card } from "@/components/ui/Card";
import { RequireScope } from "@/components/require-scope";
import { useProject } from "@/contexts/Auth";
import * as authz from "@/lib/authz.gen";
import {
  ReleaseStageBadge,
  type ReleaseStage,
} from "@/components/release-stage-badge";
import { useFeatureFlag } from "@/hooks/useFeatureFlag";
import { useRBAC } from "@/hooks/useRBAC";
import { FEATURE_FLAGS } from "@/lib/featureFlags";
import { useIconDither } from "@/components/icon-dither";
import { Text } from "@/components/ui/Text";
import { useSdkClient, useSlugs } from "@/contexts/Sdk";
import { createDefaultGatewayEndpoint } from "@/lib/mcpEndpoints";
import { useRoutes } from "@/routes";
import { invalidateAllGrants } from "@gram/client/react-query/grants.js";
import { invalidateAllMcpEndpoints } from "@gram/client/react-query/mcpEndpoints.js";
import { invalidateAllMetaMcpServers } from "@gram/client/react-query/metaMcpServers.js";
import { useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  Blocks,
  Boxes,
  Cable,
  Cloud,
  Code,
  FileCode,
  Layers,
  RefreshCw,
} from "lucide-react";
import type { ReactNode } from "react";
import { useState } from "react";
import { Link, Outlet } from "react-router";
import { toast } from "sonner";

/** Outlet wrapper for the `/mcp/add/*` server creation routes. */
export function AddMcpServerRoot(): JSX.Element {
  return <Outlet />;
}

// Most options are plain navigation; the gateway is created in place from a
// dialog, so it carries `onSelect` instead of an `href`.
type AddOption = {
  icon: ReactNode;
  title: string;
  /** A release stage shown beside the title, for options still rolling out. */
  stage?: ReleaseStage;
  description: string;
  href?: string;
  onSelect?: () => void;
  /** Set on options that create a server or gateway. */
  createsServer?: boolean;
};

function AddOptionCard({
  href,
  onSelect,
  icon,
  title,
  stage,
  description,
}: AddOption): JSX.Element {
  const { canvasRef, start, stop } = useIconDither();
  const body = (
    <Card.Entity
      icon={icon}
      iconRailClassName="isolate"
      iconTileClassName="icon-hover-pulse"
      overlay={
        <canvas
          ref={canvasRef}
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 -z-10 size-full"
        />
      }
      // The gateway is created in place, so it takes the card's own click
      // handling; everything else is wrapped in a real link below.
      onClick={onSelect}
      className={onSelect ? "cursor-pointer text-left" : undefined}
    >
      <Text
        variant="subheading"
        as="div"
        className="text-md group-hover:text-primary flex items-center gap-2 transition-colors"
      >
        {title}
        {stage ? <ReleaseStageBadge stage={stage} /> : null}
      </Text>
      <Text small muted className="mt-1">
        {description}
      </Text>
      <div className="mt-auto flex items-center justify-end pt-3">
        <span className="text-muted-foreground group-hover:text-primary flex items-center gap-1 text-sm transition-colors">
          Continue
          <ArrowRight className="size-3.5" />
        </span>
      </div>
    </Card.Entity>
  );

  if (!href) {
    return (
      <div className="h-full" onMouseEnter={start} onMouseLeave={stop}>
        {body}
      </div>
    );
  }
  return (
    <Link
      to={href}
      onMouseEnter={start}
      onMouseLeave={stop}
      className="focus-visible:ring-ring block h-full no-underline hover:no-underline focus-visible:ring-2 focus-visible:ring-offset-2 focus-visible:outline-none"
    >
      {body}
    </Link>
  );
}

function GatedAddOptionCard(option: AddOption): JSX.Element {
  const project = useProject();
  if (!option.createsServer) return <AddOptionCard {...option} />;
  return (
    <RequireScope
      check={[
        authz.mcpServers(project.id).create(),
        authz.mcpServers(project.id).write(),
      ]}
      level="component"
      className="h-full w-full"
    >
      {/* The wrapper only stops pointer events; a disabled card drops its
          link and action so the keyboard cannot reach them either. */}
      {({ disabled }) =>
        disabled ? (
          <AddOptionCard {...option} href={undefined} onSelect={undefined} />
        ) : (
          <AddOptionCard {...option} />
        )
      }
    </RequireScope>
  );
}

function AddOptionGrid({ options }: { options: AddOption[] }): JSX.Element {
  // Two columns at most. The page column is capped at max-w-7xl (1280px) and
  // each card spends a fixed 160px on its icon rail, so a third column leaves
  // the copy about 240px and it wraps to four lines. The 1→2 step is a
  // container query rather than a viewport one: the sidebar narrows this
  // column, so viewport width says nothing about the room the cards have.
  return (
    <div className="@4xl/main:grid-cols-2 grid grid-cols-1 gap-4">
      {options.map((option) => (
        <GatedAddOptionCard key={option.title} {...option} />
      ))}
    </div>
  );
}

/**
 * The single entry point for bringing a server under the gateway. Options are
 * grouped by how the server is reached — hosted remotely, through a tunnel, or
 * already reachable by clients — rather than by which backend table backs it.
 * OpenAPI and functions stay reachable here, under Advanced, and nowhere else
 * in the navigation.
 */
export default function AddMcpServer(): JSX.Element {
  const routes = useRoutes();
  const client = useSdkClient();
  const queryClient = useQueryClient();
  const { orgSlug } = useSlugs();
  const [gatewayDialogOpen, setGatewayDialogOpen] = useState(false);
  const [gatewayName, setGatewayName] = useState("");

  // Creation is two calls: the gateway, then its default address. The address
  // is best-effort (createDefaultGatewayEndpoint warns rather than throwing),
  // so a failure there still lands the user on a usable gateway page.
  const handleCreateGateway = async () => {
    const gateway = await client.metaMcp.create({
      createMetaMcpServerForm: { name: gatewayName },
    });

    if (orgSlug) {
      await createDefaultGatewayEndpoint(
        client,
        gateway.id,
        gateway.name,
        orgSlug,
      );
    }

    // Only the lists on screen refetch now; the rest refetch when next shown.
    // Refetching every cached list re-read each project's gateways once the
    // role editor had loaded them. Grants refetch because creating the gateway
    // gave its creator Manage on it, which its Settings tab checks; that
    // refetch is not awaited so a slow grants call never holds the dialog.
    void invalidateAllGrants(queryClient);
    await Promise.all([
      invalidateAllMetaMcpServers(queryClient),
      invalidateAllMcpEndpoints(queryClient),
    ]);
    toast.success(`Gateway "${gateway.name}" created`);
    routes.mcp.gateway.overview.goTo(gateway.id);
  };

  const functionsAvailable = useFunctionsAvailable();
  const oktaSync = useFeatureFlag(FEATURE_FLAGS.oktaMcpImport);
  // The Sync from Okta page needs org:admin, so nobody else is offered it.
  const { hasScope } = useRBAC();
  const canSyncFromOkta =
    oktaSync.status === "enabled" && hasScope("org:admin");
  const connectOptions: AddOption[] = [
    {
      href: routes.mcp.catalog.href(),
      icon: <Blocks className="text-foreground size-10" strokeWidth={1.25} />,
      title: "From the catalog",
      description:
        "Pick a reviewed third-party server — Salesforce, Datadog, Linear, Slack, Okta and more.",
    },
    {
      href: routes.mcp.add.remote.href(),
      createsServer: true,
      icon: <Cloud className="text-foreground size-10" strokeWidth={1.25} />,
      title: "Hosted remotely",
      description:
        "Add a server that already runs elsewhere by its URL, proxied or not.",
    },
    {
      href: routes.mcp.add.tunneled.href(),
      createsServer: true,
      icon: <Cable className="text-foreground size-10" strokeWidth={1.25} />,
      title: "Reachable through a tunnel",
      description:
        "Connect a server running inside your own network through a tunnel.",
    },
    ...(canSyncFromOkta
      ? [
          {
            href: routes.mcp.add.okta.href(),
            icon: (
              <RefreshCw
                className="text-foreground size-10"
                strokeWidth={1.25}
              />
            ),
            title: "Sync from Okta",
            stage: "preview" as const,
            description:
              "Catalog servers for the applications your people already use in Okta.",
          },
        ]
      : []),
  ];

  const gatewayOptions: AddOption[] = [
    {
      onSelect: () => setGatewayDialogOpen(true),
      createsServer: true,
      icon: <Layers className="text-foreground size-10" strokeWidth={1.25} />,
      title: "New gateway",
      description:
        "One address fronting a set of servers. Pick its members after creating it.",
    },
  ];

  const advancedOptions: AddOption[] = [
    {
      href: routes.mcp.add.openapi.href(),
      icon: <FileCode className="text-foreground size-10" strokeWidth={1.25} />,
      title: "From your API",
      description: "Upload an OpenAPI document to generate tools.",
    },
    {
      href: routes.mcp.add.fromSource.href(),
      createsServer: true,
      icon: <Boxes className="text-foreground size-10" strokeWidth={1.25} />,
      title: "From an existing source",
      description: functionsAvailable
        ? "Build a server from an OpenAPI document or function this project already has."
        : "Build a server from an OpenAPI document this project already has.",
    },
    ...(functionsAvailable
      ? [
          {
            href: routes.mcp.add.function.href(),
            icon: (
              <Code className="text-foreground size-10" strokeWidth={1.25} />
            ),
            title: "Write custom code",
            description: "Create tools with TypeScript functions.",
          },
        ]
      : []),
  ];

  return (
    <SettingsPage
      scope={["mcp:create", "mcp:write"]}
      title="Add MCP server"
      description="Bring a server under the gateway so you can put it in front of your people."
    >
      {/* SettingsPage stacks its sections at gap-8, and Page.Section already
          carries its own bottom margin — together that leaves a hole between
          the page title and the first group of options. One wrapper with its
          own spacing keeps the page tight without changing the shared
          template for every page that uses it. */}
      <div className="-mt-6 flex flex-col gap-6">
        <SettingsSection>
          <SettingsSection.Header>
            <SettingsSection.Title>Add a server</SettingsSection.Title>
            <SettingsSection.Description>
              Pick the option that matches how the server is reached.
            </SettingsSection.Description>
          </SettingsSection.Header>
          <AddOptionGrid options={connectOptions} />
        </SettingsSection>

        <SettingsSection>
          <SettingsSection.Header>
            <SettingsSection.Title>Group servers</SettingsSection.Title>
            <SettingsSection.Description>
              Put several servers behind a single address so people connect once
              instead of per server.
            </SettingsSection.Description>
          </SettingsSection.Header>
          <AddOptionGrid options={gatewayOptions} />
        </SettingsSection>

        <SettingsSection>
          <SettingsSection.Header>
            <SettingsSection.Title>Advanced</SettingsSection.Title>
            <SettingsSection.Description>
              Build a server from your own API or code instead of connecting one
              that already exists.
            </SettingsSection.Description>
          </SettingsSection.Header>
          <AddOptionGrid options={advancedOptions} />
        </SettingsSection>
      </div>

      <InputDialog
        open={gatewayDialogOpen}
        onOpenChange={setGatewayDialogOpen}
        title="Create gateway"
        description="One MCP endpoint fronting a set of MCP servers. Add members after creating it."
        submitButtonText="Create"
        // The dialog's own onSubmit keeps it open and its button disabled until
        // the gateway, its address and the refreshed lists are done, so a slow
        // create can't be submitted twice.
        onSubmit={handleCreateGateway}
        inputs={{
          label: "Gateway name",
          placeholder: "My Gateway",
          value: gatewayName,
          onChange: setGatewayName,
          validate: (value) => value.length > 0 && value.length <= 40,
          hint: (value) => (
            <div className="flex w-full justify-between">
              <p className="text-destructive">
                {value.length > 40 && "Must be 40 characters or less"}
              </p>
              <p>{value.length}/40</p>
            </div>
          ),
        }}
      />
    </SettingsPage>
  );
}
