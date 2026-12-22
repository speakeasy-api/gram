import { enumPresentation } from "@/lib/enum";
import {
  Alert,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/ui/Alert";
import { useOrganization } from "@/contexts/Auth";
import { ArrowLeft, ChevronRight, CircleCheck } from "lucide-react";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { invalidatePlatformMCPOnboarding } from "@gram/client/react-query/platformMCPOnboarding.js";
import { useCallback, useEffect, useRef, useState } from "react";
import { useIsCurrentOrganization } from "@/hooks/useIsCurrentOrganization";
import { useRBAC } from "@/hooks/useRBAC";

import { AgentPlatformPickerItem } from "@/pages/setup/components/agent-platform-picker-item";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import {
  type PlatformMCPClientFamily as ClientFamily,
  usePlatformMCPClientChoice,
} from "@/lib/platform-mcp-client-choice";
import { mcpServerRouteParam } from "@/lib/sources";
import { Link } from "react-router";
import { CopyButton } from "@/components/ui/CopyButton";
import { Dialog } from "@/components/ui/Dialog";
import { FeatureName } from "@gram/client/models/components/setproductfeaturerequestbody.js";
import { useSearchParams } from "react-router";
import {
  ANTIGRAVITY_CLI,
  supportsPlatformMCPPackages,
} from "./platform-mcp-cli-clients";
import { Page } from "@/components/page-layout";
import {
  PlatformMCPInstallWalkthrough,
  type PlatformMCPInstallMethod,
} from "./platform-mcp-install-walkthrough";
import type { PlatformMCPOnboarding } from "@gram/client/models/components/platformmcponboarding.js";
import { Skeleton } from "@/components/ui/Skeleton";
import { Spinner } from "@/components/ui/Spinner";
import { Text } from "@/components/ui/Text";
import { cn } from "@/lib/utils";
import { invalidateAllProductFeatures } from "@gram/client/react-query/productFeatures.js";
import { useFeaturesSetMutation } from "@gram/client/react-query/featuresSet.js";
import { useOrganizationPlatformMCPOnboarding } from "@/hooks/useOrganizationPlatformMCPOnboarding";
import { useQueryClient } from "@tanstack/react-query";

const clients: Array<{
  id: ClientFamily;
  label: string;
  description: string;
}> = [
  {
    id: "claude_code",
    label: "Claude Code",
    description: "Anthropic CLI & IDE agent",
  },
  {
    id: "claude_cowork",
    label: "Claude Cowork",
    description: "Claude's autonomous desktop assistant",
  },
  {
    id: "codex",
    label: "OpenAI Codex",
    description: "Codex CLI & Codex mode in the ChatGPT app",
  },
  { id: "cursor", label: "Cursor", description: "AI-powered code editor" },
  {
    id: "opencode",
    label: "opencode",
    description: "Open-source terminal coding agent",
  },
  ANTIGRAVITY_CLI,
  {
    id: "other",
    label: "Other agent",
    description: "Any MCP-capable agent",
  },
];

function starterPrompt(
  currentProjectSlug: string | undefined,
  usePackagedSkill: boolean,
): string {
  if (usePackagedSkill) {
    return currentProjectSlug
      ? `Use the get-started-with-platform-mcp skill to help me add my first MCP server to my Speakeasy project ${currentProjectSlug}.`
      : "Use the get-started-with-platform-mcp skill to help me add my first MCP server to one of my Speakeasy projects.";
  }

  if (currentProjectSlug) {
    return `Help me add a reviewed MCP server from the catalogue to the project currently being set up: ${currentProjectSlug}. Show the available catalogue options, then ask me to choose one. Inspect the chosen server and collect only its declared non-secret configuration, including declared URL values where applicable. Register it privately, send me to the secure dashboard setup when needed, verify it is ready, and then ask whether to share it through one of this project's plugins. Do not ask me to paste API keys, tokens, passwords, OAuth codes, client secrets, or secret headers into chat. Do not ask me for the MCP server endpoint itself; use the reviewed catalogue entry selected for this project.`;
  }

  return "Help me add a reviewed MCP server to a project. Show the available catalogue options and eligible projects, then ask me to choose one of each. Inspect the chosen server and collect only its declared non-secret configuration, including declared URL values where applicable. Register it privately, send me to the secure dashboard setup when needed, verify it is ready, and then ask whether to share it through one of that project's plugins. Do not ask me to paste API keys, tokens, passwords, OAuth codes, client secrets, or secret headers into chat. Do not ask me for the MCP server endpoint itself; use the reviewed catalogue entry selected for this project.";
}

export function PlatformMCPOnboardingContent({
  currentProjectSlug,
  embeddedInProjectSetup = false,
  onSetupComplete,
  sheetOnly = false,
  setupOpen = false,
  onSetupOpenChange,
  initialClient,
  autoOpen = false,
}: {
  currentProjectSlug?: string;
  embeddedInProjectSetup?: boolean;
  onSetupComplete?: () => void;
  sheetOnly?: boolean;
  setupOpen?: boolean;
  onSetupOpenChange?: (open: boolean) => void;
  initialClient?: ClientFamily;
  autoOpen?: boolean;
} = {}): JSX.Element {
  const organization = useOrganization();
  const isCurrentOrganization = useIsCurrentOrganization(organization.id);
  return (
    <PlatformMCPOnboardingContentInner
      key={organization.id}
      organizationId={organization.id}
      isCurrentOrganization={isCurrentOrganization}
      currentProjectSlug={currentProjectSlug}
      embeddedInProjectSetup={embeddedInProjectSetup}
      onSetupComplete={onSetupComplete}
      sheetOnly={sheetOnly}
      setupOpen={setupOpen}
      onSetupOpenChange={onSetupOpenChange}
      initialClient={initialClient}
      autoOpen={autoOpen}
    />
  );
}

function PlatformMCPOnboardingContentInner({
  organizationId,
  isCurrentOrganization,
  currentProjectSlug,
  embeddedInProjectSetup = false,
  onSetupComplete,
  sheetOnly = false,
  setupOpen = false,
  onSetupOpenChange,
  initialClient,
  autoOpen = false,
}: {
  organizationId: string;
  isCurrentOrganization: () => boolean;
  currentProjectSlug?: string;
  embeddedInProjectSetup?: boolean;
  onSetupComplete?: () => void;
  sheetOnly?: boolean;
  setupOpen?: boolean;
  onSetupOpenChange?: (open: boolean) => void;
  initialClient?: ClientFamily;
  autoOpen?: boolean;
}): JSX.Element {
  const queryClient = useQueryClient();
  const { hasScope, isLoading: rbacLoading } = useRBAC();
  const canAdminister = hasScope("org:admin", organizationId);
  const setupTotalStepCount =
    SETUP_PRIMER_STEP_COUNT +
    (canAdminister ? SETUP_ADMIN_LIFECYCLE_STEP_COUNT : 1);
  const organization = useOrganization();
  const [storedClientID, storeClientID] = usePlatformMCPClientChoice();
  const [accessError, setAccessError] = useState<string | null>(null);
  const [disableConfirmationOpen, setDisableConfirmationOpen] = useState(false);
  const [agentPickerOpen, setAgentPickerOpen] = useState(false);
  const [installMethodPickerOpen, setInstallMethodPickerOpen] = useState(false);
  const [selectedClientID, setSelectedClientID] = useState<ClientFamily | null>(
    initialClient ?? null,
  );
  const [selectedInstallMethod, setSelectedInstallMethod] =
    useState<PlatformMCPInstallMethod>("marketplace");
  const [setupSheetOpen, setSetupSheetOpen] = useState(false);
  const preselectedClientStartedRef = useRef(false);
  const lastSheetBodyRef = useRef<React.ReactNode>(null);
  const [searchParams, setSearchParams] = useSearchParams();
  const onboarding = useOrganizationPlatformMCPOnboarding(organizationId, {
    throwOnError: false,
    staleTime: 10_000,
    enabled: !sheetOnly || setupOpen,
    refetchInterval: setupOpen || !sheetOnly ? 5_000 : false,
    refetchIntervalInBackground: false,
  });

  useEffect(() => {
    if (!sheetOnly) return;
    if (setupOpen) {
      setSelectedClientID(initialClient ?? null);
      setAgentPickerOpen(!initialClient);
      setInstallMethodPickerOpen(false);
      setSetupSheetOpen(false);
    } else {
      preselectedClientStartedRef.current = false;
      setAgentPickerOpen(false);
      setInstallMethodPickerOpen(false);
      setSetupSheetOpen(false);
    }
  }, [initialClient, setupOpen, sheetOnly]);

  const closeSetupFlow = () => {
    setAgentPickerOpen(false);
    setInstallMethodPickerOpen(false);
    setSetupSheetOpen(false);
    onSetupOpenChange?.(false);
  };

  const openSetupFlow = () => {
    setAgentPickerOpen(true);
    setInstallMethodPickerOpen(false);
    setSetupSheetOpen(false);
    onSetupOpenChange?.(true);
  };

  useEffect(() => {
    if (!autoOpen || sheetOnly) return;
    setAgentPickerOpen(true);
    setInstallMethodPickerOpen(false);
    setSetupSheetOpen(false);
    onSetupOpenChange?.(true);
    const next = new URLSearchParams(searchParams);
    next.delete("setup");
    setSearchParams(next, { replace: true });
  }, [autoOpen, onSetupOpenChange, searchParams, setSearchParams, sheetOnly]);

  const invalidate = useCallback(async () => {
    await invalidatePlatformMCPOnboarding(queryClient, [{ gramSession: "" }], {
      refetchType: "active",
    });
  }, [queryClient]);

  const setOrganizationAccess = useFeaturesSetMutation({
    onSuccess: async () => {
      if (!isCurrentOrganization()) return;
      setAccessError(null);
      setDisableConfirmationOpen(false);
      await Promise.all([
        invalidateAllProductFeatures(queryClient),
        invalidate(),
      ]);
    },
    onError: () => {
      if (!isCurrentOrganization()) return;
      setAccessError(
        "Could not update organization-wide Platform MCP access. Try again.",
      );
    },
  });

  const setPlatformMCPAccess = (enabled: boolean) => {
    setAccessError(null);
    setOrganizationAccess.mutate({
      request: {
        setProductFeatureRequestBody: {
          organizationId,
          featureName: FeatureName.PlatformMcp,
          enabled,
        },
      },
    });
  };
  // An administrator is done once any server in the organization is shared
  // through a plugin; a member once their own agent is connected.
  const setupComplete = canAdminister
    ? (onboarding.data?.organizationSetupComplete ?? false)
    : onboarding.data?.connectionAuthState === "active";

  const selectAgentForSetup = useCallback(
    (client: PlatformMCPClient) => {
      setSelectedClientID(client.id);
      storeClientID(client.id);
      setAgentPickerOpen(false);
      if (!canChooseInstallMethod(client.id, canAdminister)) {
        setSelectedInstallMethod("manual");
        setSetupSheetOpen(true);
        return;
      }
      setInstallMethodPickerOpen(true);
    },
    [canAdminister, storeClientID],
  );

  useEffect(() => {
    if (
      !sheetOnly ||
      !setupOpen ||
      !initialClient ||
      rbacLoading ||
      !onboarding.data?.enabled ||
      preselectedClientStartedRef.current
    ) {
      return;
    }
    const client = clients.find((item) => item.id === initialClient);
    if (!client) return;

    preselectedClientStartedRef.current = true;
    selectAgentForSetup(client);
  }, [
    initialClient,
    onboarding.data?.enabled,
    rbacLoading,
    selectAgentForSetup,
    setupOpen,
    sheetOnly,
  ]);

  // Every sheet the flow shows goes through this one frame, and every
  // sheet-only branch below returns it at the same position, so React keeps
  // the sheet mounted and swaps only its body. A closing sheet keeps its last
  // body so it does not slide out empty.
  const renderSheet = (
    body: React.ReactNode | null,
    step = "",
  ): JSX.Element => {
    if (body) lastSheetBodyRef.current = body;
    return (
      <PlatformMCPSheetFrame
        open={body !== null}
        step={step}
        onOpenChange={(open) => {
          if (!open) closeSetupFlow();
        }}
      >
        {body ?? lastSheetBodyRef.current}
      </PlatformMCPSheetFrame>
    );
  };

  if (sheetOnly && !setupOpen) {
    return renderSheet(null);
  }

  if (onboarding.isLoading || rbacLoading) {
    return sheetOnly ? (
      renderSheet(
        <PlatformMCPStateBody
          eyebrow="Platform MCP"
          title="Loading setup"
          description="Loading your organization’s current setup progress."
        >
          <PlatformMCPLoading />
        </PlatformMCPStateBody>,
        "loading",
      )
    ) : (
      <PlatformMCPLoading />
    );
  }

  if (onboarding.error || !onboarding.data) {
    const unavailable = (
      <div className="flex flex-col gap-3">
        <ErrorAlert
          title="Platform MCP is unavailable"
          error="Refresh the page or try again."
        />
        <Button
          variant="secondary"
          className="self-start"
          onClick={() => void onboarding.refetch()}
        >
          Try again
        </Button>
      </div>
    );
    return sheetOnly ? (
      renderSheet(
        <PlatformMCPStateBody
          eyebrow="Platform MCP"
          title="Setup unavailable"
          description="The setup state could not be loaded."
        >
          {unavailable}
        </PlatformMCPStateBody>,
        "unavailable",
      )
    ) : (
      <div className="mx-auto mt-8 max-w-xl">{unavailable}</div>
    );
  }

  const state = onboarding.data;
  if (!state.enabled) {
    const unavailable = (
      <PlatformMCPUnavailable
        state={state}
        canAdminister={canAdminister}
        isMutating={setOrganizationAccess.isPending}
        accessError={accessError}
        onEnable={() => setPlatformMCPAccess(true)}
      />
    );
    return sheetOnly
      ? renderSheet(
          <PlatformMCPStateBody
            eyebrow="Organization access"
            title="Turn on Platform MCP"
            description="Existing connections and project distributions are kept — they stay unavailable until an organization administrator enables access."
          >
            {unavailable}
          </PlatformMCPStateBody>,
          "disabled",
        )
      : unavailable;
  }

  const activeClient =
    clients.find(
      (client) => client.id === (selectedClientID ?? storedClientID),
    ) ?? clients.find((client) => client.id === "other")!;
  // The final checklist item is the durable existing-Default-plugin attachment.
  // Earlier evidence, including an authenticated connection, is setup progress
  // rather than completion and must not unlock organization management.
  const reconnectRequired =
    state.connectionAuthState === "reauthorization_required";
  // The project wizard remains an onboarding surface even if this organization
  // already completed Platform MCP setup elsewhere. Management belongs only on
  // the standalone organization route.
  const showManagement =
    canAdminister && !embeddedInProjectSetup && setupComplete;
  const isMutating = setOrganizationAccess.isPending;
  const serverSettingsHref = state.server
    ? `/${organization.slug}/projects/${state.server.projectSlug}/mcp/${mcpServerRouteParam(state.server)}/settings`
    : null;

  const selectInstallMethod = (method: PlatformMCPInstallMethod) => {
    setSelectedInstallMethod(method);
    setInstallMethodPickerOpen(false);
    setSetupSheetOpen(true);
  };

  const preparingPreselectedClient =
    sheetOnly &&
    setupOpen &&
    !!initialClient &&
    !agentPickerOpen &&
    !installMethodPickerOpen &&
    !setupSheetOpen;
  const sheetBody = preparingPreselectedClient ? (
    <PlatformMCPStateBody
      eyebrow="Platform MCP"
      title={`Preparing ${activeClient.label}`}
      description="Loading the setup steps for this agent."
    >
      <PlatformMCPLoading />
    </PlatformMCPStateBody>
  ) : agentPickerOpen ? (
    <PlatformMCPAgentPickerBody
      isMutating={isMutating}
      totalStepCount={setupTotalStepCount}
      onSelect={selectAgentForSetup}
    />
  ) : installMethodPickerOpen ? (
    <PlatformMCPInstallMethodBody
      client={activeClient}
      canAdminister={canAdminister}
      totalStepCount={setupTotalStepCount}
      onBack={() => {
        setInstallMethodPickerOpen(false);
        setAgentPickerOpen(true);
      }}
      onSelect={selectInstallMethod}
    />
  ) : setupSheetOpen ? (
    <PlatformMCPSetupBody
      open
      state={state}
      canAdminister={canAdminister}
      currentProjectSlug={currentProjectSlug}
      activeClient={activeClient}
      installMethod={selectedInstallMethod}
      isMutating={isMutating}
      serverSettingsHref={serverSettingsHref}
      onBackToInstallMethod={() => {
        setSetupSheetOpen(false);
        if (!canChooseInstallMethod(activeClient.id, canAdminister)) {
          setAgentPickerOpen(true);
          return;
        }
        setInstallMethodPickerOpen(true);
      }}
      onDone={() => {
        closeSetupFlow();
        onSetupComplete?.();
      }}
    />
  ) : null;
  const sheetStep = preparingPreselectedClient
    ? "preparing"
    : agentPickerOpen
      ? "agent"
      : installMethodPickerOpen
        ? "install-method"
        : "setup";
  const setupSheets = renderSheet(sheetBody, sheetStep);

  if (sheetOnly) {
    return setupSheets;
  }

  return (
    <div className="mx-auto flex w-full max-w-5xl flex-col gap-6">
      {!embeddedInProjectSetup ? (
        <Page.Section>
          <Page.Section.Title stage="preview">Platform MCP</Page.Section.Title>
          <Page.Section.Description className="max-w-3xl">
            Manage MCPs, Risk Policies and explore logs in your favorite agent.
          </Page.Section.Description>
          {showManagement ? (
            <Page.Section.Body>
              <Text variant="subheading" className="mb-3">
                Manage Platform MCP
              </Text>
              <PlatformMCPManagement
                state={state}
                isMutating={setOrganizationAccess.isPending}
                accessError={accessError}
                onDisable={() => setDisableConfirmationOpen(true)}
              />
            </Page.Section.Body>
          ) : null}
        </Page.Section>
      ) : null}

      {reconnectRequired ? (
        <PlatformMCPReconnect
          reason={state.reauthorizationReason}
          isMutating={isMutating}
          onReconnect={openSetupFlow}
        />
      ) : null}

      <section
        className="border bg-card p-6"
        aria-labelledby={
          embeddedInProjectSetup ? undefined : "platform-mcp-setup"
        }
        aria-label={embeddedInProjectSetup ? "Agent setup" : undefined}
      >
        <div className="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
          <div>
            {!embeddedInProjectSetup ? (
              <Text variant="subheading" id="platform-mcp-setup">
                {setupComplete ? "Set up another agent" : "Set up Platform MCP"}
              </Text>
            ) : null}
            <Text muted small className="mt-2 max-w-2xl">
              {setupComplete
                ? "Connect another agent. The checklist shows what already exists in this organization."
                : canAdminister
                  ? "Connect an agent, then add an MCP server, finish any setup it needs, and share it through a plugin. Steps your organization has already done show as complete."
                  : "Connect and authorize your agent. Your existing role will decide which projects, MCP servers, plugins, skills and operational data it can use."}
            </Text>
          </div>
          {!agentPickerOpen ? (
            <Button disabled={isMutating} onClick={openSetupFlow}>
              <Button.Text>Start setup</Button.Text>
            </Button>
          ) : null}
        </div>
      </section>

      {setupSheets}

      <Dialog
        open={canAdminister && disableConfirmationOpen}
        onOpenChange={(open) => {
          if (!setOrganizationAccess.isPending) {
            setDisableConfirmationOpen(open);
          }
        }}
      >
        <Dialog.Content closeable={!setOrganizationAccess.isPending}>
          <Dialog.Header>
            <Dialog.Title>
              Disable Platform MCP for this organization?
            </Dialog.Title>
            <Dialog.Description>
              This immediately prevents everyone in this organization from
              connecting to or using Platform MCP. Existing connections and
              project distributions are retained, but they cannot be used until
              an organization administrator enables Platform MCP again.
            </Dialog.Description>
          </Dialog.Header>
          <Dialog.Footer>
            <Button
              variant="secondary"
              disabled={setOrganizationAccess.isPending}
              onClick={() => setDisableConfirmationOpen(false)}
            >
              Cancel
            </Button>
            <Button
              variant="destructive-primary"
              disabled={setOrganizationAccess.isPending}
              onClick={() => setPlatformMCPAccess(false)}
            >
              <Button.Text>
                {setOrganizationAccess.isPending
                  ? "Disabling…"
                  : "Disable Platform MCP"}
              </Button.Text>
            </Button>
          </Dialog.Footer>
        </Dialog.Content>
      </Dialog>
    </div>
  );
}

/**
 * The one sheet the whole setup flow renders into. Loading, agent, install
 * method and setup steps swap its body rather than each opening a sheet of
 * their own, so moving between them does not replay the slide-in and the
 * overlay fade.
 */
function PlatformMCPSheetFrame({
  open,
  step,
  onOpenChange,
  children,
}: {
  open: boolean;
  step: string;
  onOpenChange: (open: boolean) => void;
  children?: React.ReactNode;
}): JSX.Element {
  const contentRef = useRef<HTMLDivElement>(null);
  const shownStepRef = useRef<string | null>(null);
  useEffect(() => {
    const previousStep = shownStepRef.current;
    shownStepRef.current = open ? step : null;
    // Radix focuses the sheet when it opens. A step change inside an open
    // sheet only swaps its body, so move focus to the sheet ourselves; it is
    // labelled by the new step's title, which screen readers then announce.
    if (open && previousStep !== null && previousStep !== step) {
      contentRef.current?.focus();
    }
  }, [open, step]);

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        ref={contentRef}
        side="right"
        className="flex w-full flex-col overflow-hidden sm:max-w-[662px]"
      >
        {children}
      </SheetContent>
    </Sheet>
  );
}

function PlatformMCPStateBody({
  eyebrow,
  title,
  description,
  footer,
  children,
}: {
  eyebrow: string;
  title: string;
  description: string;
  footer?: React.ReactNode;
  children?: React.ReactNode;
}): JSX.Element {
  // Same frame as the setup wizard's instrumentation sheet: the accessible
  // header is visually hidden, the heading block lives in the body as
  // eyebrow → heading → one line of context, and actions sit in a footer bar
  // divided by a hairline.
  return (
    <>
      <SheetHeader className="sr-only">
        <SheetTitle>{title}</SheetTitle>
        <SheetDescription>{description}</SheetDescription>
      </SheetHeader>
      <div className="w-full min-w-0 flex-1 space-y-4 overflow-y-auto px-6 pt-6 pr-14 pb-6">
        <div>
          <p className="text-muted-foreground text-[11px] font-medium tracking-wider uppercase">
            {eyebrow}
          </p>
          <h3 className="text-foreground mt-1 text-lg font-semibold">
            {title}
          </h3>
          <p className="text-muted-foreground mt-1 text-sm">{description}</p>
        </div>
        {children}
      </div>
      {footer && (
        <div className="border-border flex items-center justify-end border-t px-6 py-4">
          {footer}
        </div>
      )}
    </>
  );
}

function PlatformMCPUnavailable({
  state,
  canAdminister,
  isMutating,
  accessError,
  onEnable,
}: {
  state: PlatformMCPOnboarding;
  canAdminister: boolean;
  isMutating: boolean;
  accessError: string | null;
  onEnable: () => void;
}): JSX.Element {
  return (
    <div className="space-y-4">
      {!state.enabled && (
        <div className="border-border bg-card flex flex-col gap-3 border p-4">
          <Text muted small>
            {canAdminister
              ? "Enable Platform MCP for this organization before connecting an agent. No connection is created or restored automatically."
              : "Platform MCP is not enabled for this organization. Ask an organization administrator to enable it before connecting your agent."}
          </Text>
          {canAdminister && (
            <Button
              className="self-start"
              disabled={isMutating}
              onClick={onEnable}
            >
              <Button.Text>
                {isMutating ? "Enabling…" : "Enable Platform MCP"}
              </Button.Text>
            </Button>
          )}
        </div>
      )}
      {accessError && (
        <ErrorAlert title="Could not enable Platform MCP" error={accessError} />
      )}
    </div>
  );
}

function PlatformMCPReconnect({
  reason,
  isMutating,
  onReconnect,
}: {
  reason: string;
  isMutating: boolean;
  onReconnect: () => void;
}): JSX.Element {
  const messages = {
    idle_expired:
      "This connection was not refreshed for 30 days. Reconnect to start a new authorization period.",
    authorization_expired:
      "This connection reached its 90-day authorization limit. Reconnect to continue using Platform MCP.",
    refresh_invalidated:
      "This connection was reset because a refresh credential could not be safely accepted. Reconnect to continue.",
    authorization_changed:
      "Your current organization authorization no longer matches this connection. Reconnect after confirming your access.",
    revoked:
      "This connection or its OAuth client was revoked. Reconnect with a supported client to continue.",
    security_reset:
      "This connection was reset for security. Reconnect before using Platform MCP again.",
    "": "This connection can no longer refresh silently. Reconnect to continue using Platform MCP.",
  } as const;

  return (
    <Alert variant="warning">
      <div className="flex flex-1 flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <AlertTitle>Reconnect Platform MCP</AlertTitle>
          <AlertDescription>
            {enumPresentation(messages, reason, messages[""])}
          </AlertDescription>
        </div>
        <Button
          className="shrink-0 self-start"
          disabled={isMutating}
          onClick={onReconnect}
        >
          <Button.Text>Reconnect Platform MCP</Button.Text>
        </Button>
      </div>
    </Alert>
  );
}

function PlatformMCPManagement({
  state,
  isMutating,
  accessError,
  onDisable,
}: {
  state: PlatformMCPOnboarding;
  isMutating: boolean;
  accessError: string | null;
  onDisable: () => void;
}): JSX.Element {
  const reconnectRequired =
    state.connectionAuthState === "reauthorization_required";
  const connected = state.connectionAuthState === "active";
  const connectionStatus = reconnectRequired
    ? "Reconnect required"
    : connected
      ? "Connected"
      : "Not connected";
  const connectionVariant = connected ? "success" : "warning";
  const serverStatus = state.server
    ? state.plugin
      ? `${state.server.name} is in ${state.plugin.name}`
      : `${state.server.name} is in no plugin`
    : "No MCP server yet";

  return (
    <div className="mb-6 grid gap-4 rounded-xl border bg-card p-5 lg:grid-cols-2">
      <div className="space-y-4">
        <div className="flex flex-wrap items-center gap-2">
          <Text variant="subheading">Organization access</Text>
          <Badge variant="success" size="sm">
            Enabled
          </Badge>
        </div>
        <Text muted small className="max-w-xl">
          Platform MCP is available to organization administrators. Disabling it
          stops every person in this organization from connecting to or using
          Platform MCP; it does not delete existing connections or project
          distributions.
        </Text>
        <Button
          variant="destructive-secondary"
          className="self-start"
          disabled={isMutating}
          onClick={onDisable}
        >
          <Button.Text>Disable organization access</Button.Text>
        </Button>
        {accessError && (
          <ErrorAlert
            title="Could not update Platform MCP access"
            error={accessError}
          />
        )}
      </div>

      <div className="space-y-4 border-t pt-4 lg:border-t-0 lg:border-l lg:pt-0 lg:pl-5">
        <div>
          <Text variant="subheading">Current setup status</Text>
          <Text muted small className="mt-1">
            Your own connection, and the newest MCP server you can see in this
            organization.
          </Text>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <ManagementStatus label="Your connection" variant={connectionVariant}>
            {connectionStatus}
          </ManagementStatus>
          <ManagementStatus
            label="Newest MCP server"
            variant={state.plugin ? "success" : "neutral"}
          >
            {serverStatus}
          </ManagementStatus>
        </div>
        <div>
          <Text small className="font-medium">
            Core Platform MCP tools
          </Text>
          <div className="mt-2 flex flex-wrap gap-1.5">
            {[
              "get_platform_context",
              "list_projects",
              "search_mcp_catalog",
              "inspect_mcp_candidate",
              "register_platform_mcp_for_project",
              "get_platform_mcp_onboarding_status",
              "attach_platform_mcp_identity_provider",
              "distribute_mcp_to_plugin",
            ].map((tool) => (
              <code
                key={tool}
                className="rounded border bg-muted/30 px-1.5 py-0.5 text-xs"
              >
                {tool}
              </code>
            ))}
          </div>
          <Text muted small className="mt-2">
            These tools discover reviewed options, guide secure setup and
            readiness, and add a ready MCP to one exact existing plugin in the
            chosen project.
          </Text>
        </div>
      </div>
    </div>
  );
}

function ManagementStatus({
  label,
  variant,
  children,
}: {
  label: string;
  variant: "neutral" | "information" | "success" | "warning";
  children: string;
}): JSX.Element {
  return (
    <div className="rounded-lg border p-3">
      <Text muted small>
        {label}
      </Text>
      <Badge variant={variant} size="sm" className="mt-1">
        {children}
      </Badge>
    </div>
  );
}

function CopyValue({
  label,
  value,
  codeBlock = false,
  onCopy,
}: {
  label: string;
  value: string;
  codeBlock?: boolean;
  onCopy?: () => void;
}): JSX.Element {
  return (
    <div>
      <Text small muted className="mb-1">
        {label}
      </Text>
      <div
        className={
          codeBlock
            ? "border-border bg-muted/30 relative rounded-md border p-3"
            : "border-border bg-muted/30 flex items-center gap-2 rounded-md border px-3 py-2"
        }
      >
        <code
          className={
            codeBlock
              ? "block overflow-x-auto whitespace-pre text-xs"
              : "min-w-0 flex-1 break-words whitespace-normal text-xs"
          }
        >
          {value}
        </code>
        <CopyButton
          text={value}
          size="xs"
          tooltip={`Copy ${label.toLowerCase()}`}
          className={codeBlock ? "absolute top-2 right-2" : undefined}
          onCopy={onCopy}
        />
      </div>
    </div>
  );
}

type PlatformMCPClient = (typeof clients)[number];

function canChooseInstallMethod(
  client: ClientFamily,
  canAdminister: boolean,
): boolean {
  return (
    supportsPlatformMCPPackages(client) &&
    (canAdminister || (client !== "claude_cowork" && client !== "cursor"))
  );
}

const SETUP_PRIMER_STEP_COUNT = 2;
const SETUP_ADMIN_LIFECYCLE_STEP_COUNT = 4;

function PlatformMCPProgress({
  step,
  totalStepCount,
}: {
  step: number;
  totalStepCount: number;
}): JSX.Element {
  return (
    <div className="flex items-center gap-1.5 px-6 pt-6 pr-14">
      {Array.from({ length: totalStepCount }, (_, index) => (
        <span
          key={index}
          className={cn(
            "h-1 rounded-full transition-all",
            index === step - 1
              ? "bg-foreground w-6"
              : index < step - 1
                ? "bg-foreground/40 w-4"
                : "bg-border w-4",
          )}
        />
      ))}
      <span className="text-muted-foreground ml-auto text-[11px] tabular-nums">
        {step}/{totalStepCount}
      </span>
    </div>
  );
}

function PlatformMCPAgentPickerBody({
  isMutating,
  totalStepCount,
  onSelect,
}: {
  isMutating: boolean;
  totalStepCount: number;
  onSelect: (client: PlatformMCPClient) => void;
}): JSX.Element {
  return (
    <>
      <SheetHeader className="sr-only">
        <SheetTitle>Choose an agent</SheetTitle>
        <SheetDescription>
          Choose the coding agent where you want to install Platform MCP.
        </SheetDescription>
      </SheetHeader>
      <PlatformMCPProgress step={1} totalStepCount={totalStepCount} />
      <div className="flex-1 overflow-y-auto">
        <div className="px-6 pt-6 pb-10">
          <p className="text-eyebrow">Step 1</p>
          <h2 className="text-display-xs mt-1 font-thin">Choose an agent</h2>
          <p className="text-muted-foreground mt-2 text-sm">
            Pick your agent to see its setup options.
          </p>
          <div className="mt-5 space-y-2">
            {clients.map((client) => (
              <AgentPlatformPickerItem
                key={client.id}
                platformId={client.id.replaceAll("_", "-")}
                name={client.label}
                description={client.description}
                disabled={isMutating}
                onClick={() => onSelect(client)}
              />
            ))}
          </div>
        </div>
      </div>
    </>
  );
}

function PlatformMCPInstallMethodBody({
  client,
  canAdminister,
  totalStepCount,
  onBack,
  onSelect,
}: {
  client: PlatformMCPClient;
  canAdminister: boolean;
  totalStepCount: number;
  onBack: () => void;
  onSelect: (method: PlatformMCPInstallMethod) => void;
}): JSX.Element {
  // No reviewed plugin package is built for an agent we have not certified, so
  // the marketplace route is closed and only the remote MCP config is offered.
  const supportsPackages = canChooseInstallMethod(client.id, canAdminister);
  const methods: Array<{
    id: PlatformMCPInstallMethod;
    title: string;
    description: string;
    recommended?: boolean;
  }> = supportsPackages
    ? [
        {
          id: "marketplace",
          title: "Install from the Speakeasy marketplace",
          recommended: true,
          description:
            client.id === "antigravity"
              ? "Install Platform MCP and the reviewed skills from a local copy of the Speakeasy marketplace."
              : "Install the reviewed plugin and receive future updates from the public GitHub marketplace.",
        },
        {
          id: "manual",
          title: "Connect the MCP manually",
          description:
            "Configure only the remote MCP without the reviewed catalogue workflow skill.",
        },
      ]
    : // The marketplace route is listed only where a reviewed package exists.
      // Offering it greyed out here would read as an organization problem
      // rather than what it is: no plugin is built for an uncertified agent.
      [
        {
          id: "manual",
          title: "Connect the MCP manually",
          description:
            "Configure the remote MCP in your agent's own configuration. The reviewed catalogue workflow skill is not installed.",
        },
      ];

  return (
    <>
      <SheetHeader className="sr-only">
        <SheetTitle>Choose an install method</SheetTitle>
        <SheetDescription>
          Choose how to install Platform MCP for {client.label}.
        </SheetDescription>
      </SheetHeader>
      <PlatformMCPProgress step={2} totalStepCount={totalStepCount} />
      <div className="flex-1 overflow-y-auto">
        <div className="px-6 pt-6 pb-10">
          <p className="text-eyebrow">Step 2</p>
          <h2 className="text-display-xs mt-1 font-thin">
            Choose an install method
          </h2>
          <p className="text-muted-foreground mt-2 text-sm">
            Install Platform MCP for your {client.label} account. Installation
            never grants access by itself; you&apos;ll authorize in the
            following step.
          </p>
          <div className="mt-5 space-y-2">
            {methods.map((method) => (
              <button
                key={method.id}
                type="button"
                onClick={() => onSelect(method.id)}
                className="border-border bg-card hover:border-foreground/20 flex w-full items-center gap-4 border p-4 text-left transition-all"
              >
                <div className="min-w-0 flex-1 space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <p className="text-foreground text-sm font-medium">
                      {method.title}
                    </p>
                    {method.recommended && (
                      <Badge variant="success">Recommended</Badge>
                    )}
                  </div>
                  <p className="text-muted-foreground text-xs">
                    {method.description}
                  </p>
                </div>
                <ChevronRight className="text-muted-foreground h-4 w-4 shrink-0" />
              </button>
            ))}
          </div>
        </div>
      </div>
      <SheetFooter className="border-border border-t px-6 py-4">
        <Button variant="tertiary" onClick={onBack}>
          <Button.LeftIcon>
            <ArrowLeft className="h-3 w-3" />
          </Button.LeftIcon>
          <Button.Text>Back</Button.Text>
        </Button>
      </SheetFooter>
    </>
  );
}

type PlatformMCPStep = {
  title: string;
  complete: boolean;
};

type PlatformMCPSetupBodyProps = {
  open: boolean;
  state: PlatformMCPOnboarding;
  canAdminister: boolean;
  currentProjectSlug?: string;
  activeClient: PlatformMCPClient;
  installMethod: PlatformMCPInstallMethod;
  isMutating: boolean;
  /** The server's settings page, where its sign-in or credentials are set up. */
  serverSettingsHref: string | null;
  onBackToInstallMethod: () => void;
  onDone: () => void;
};

/** The setup steps in a sheet of their own, outside the shared setup flow. */
export function PlatformMCPSetupSheet({
  onOpenChange,
  ...props
}: PlatformMCPSetupBodyProps & {
  onOpenChange: (open: boolean) => void;
}): JSX.Element {
  return (
    <PlatformMCPSheetFrame
      open={props.open}
      step="setup"
      onOpenChange={onOpenChange}
    >
      <PlatformMCPSetupBody {...props} />
    </PlatformMCPSheetFrame>
  );
}

function PlatformMCPSetupBody({
  open,
  state,
  canAdminister,
  currentProjectSlug,
  activeClient,
  installMethod,
  isMutating,
  serverSettingsHref,
  onBackToInstallMethod,
  onDone,
}: PlatformMCPSetupBodyProps): JSX.Element {
  const connected = state.connectionAuthState === "active";
  // The server reports whether setup is finished: only a failed latest check
  // holds the step open.
  const serverWorking = !!state.server && state.serverSetUp;
  const steps: PlatformMCPStep[] = canAdminister
    ? [
        { title: "Install and authenticate", complete: connected },
        { title: "Add an MCP server", complete: !!state.server },
        { title: "Finish setting up the MCP", complete: serverWorking },
        { title: "Share it through a plugin", complete: !!state.plugin },
      ]
    : [{ title: "Install and authenticate", complete: connected }];
  const firstIncompleteStepIndex = steps.findIndex((step) => !step.complete);
  const evidenceStepIndex =
    firstIncompleteStepIndex === -1
      ? steps.length - 1
      : firstIncompleteStepIndex;
  const completedStepCount = steps.filter((step) => step.complete).length;
  const [storedCurrentStepIndex, setCurrentStepIndex] =
    useState(evidenceStepIndex);
  const [skippedSteps, setSkippedSteps] = useState<Set<number>>(
    () => new Set(),
  );
  const currentStepIndex = Math.min(
    storedCurrentStepIndex,
    Math.max(steps.length - 1, 0),
  );
  const [completionAcknowledgementStep, setCompletionAcknowledgementStep] =
    useState<number | null>(null);
  const wasOpenRef = useRef(false);
  const completedStepCountRef = useRef(completedStepCount);
  const currentStep = steps[currentStepIndex]!;
  const currentStepSkipped = skippedSteps.has(currentStepIndex);
  const hasUnfinishedSkips = steps.some(
    (step, index) => skippedSteps.has(index) && !step.complete,
  );
  const isAcknowledgingCompletion = completionAcknowledgementStep !== null;

  useEffect(() => {
    const wasOpen = wasOpenRef.current;
    const previousCompletedStepCount = completedStepCountRef.current;
    wasOpenRef.current = open;
    completedStepCountRef.current = completedStepCount;

    if (!open) {
      setCompletionAcknowledgementStep(null);
      return;
    }

    if (!wasOpen) {
      setSkippedSteps(new Set());
      // Every newly selected agent and install method starts with the actual
      // installation instructions, even when this organization completed an
      // earlier Platform MCP workflow. Existing evidence still marks later
      // steps complete and lets the user advance through them immediately.
      setCurrentStepIndex(0);
      setCompletionAcknowledgementStep(null);
      return;
    }

    if (
      completionAcknowledgementStep === null &&
      completedStepCount > previousCompletedStepCount &&
      !currentStepSkipped &&
      currentStepIndex === previousCompletedStepCount
    ) {
      setCompletionAcknowledgementStep(currentStepIndex);
    }
  }, [
    completedStepCount,
    completionAcknowledgementStep,
    currentStepIndex,
    currentStepSkipped,
    open,
  ]);

  useEffect(() => {
    if (completionAcknowledgementStep === null) return;

    const timer = window.setTimeout(() => {
      setCompletionAcknowledgementStep(null);
      setCurrentStepIndex(evidenceStepIndex);
    }, 1_250);
    return () => window.clearTimeout(timer);
  }, [completionAcknowledgementStep, evidenceStepIndex]);

  const primerStepCount = canChooseInstallMethod(activeClient.id, canAdminister)
    ? SETUP_PRIMER_STEP_COUNT
    : 1;
  const totalStepCount = primerStepCount + steps.length;
  const showServerSetup = !!state.server && !serverWorking;

  const stepCompleted = (message: string): JSX.Element => (
    <div className="border-success/40 bg-success/5 flex min-h-48 flex-col items-center justify-center gap-3 border px-6 text-center">
      <CircleCheck className="text-success size-7" aria-hidden="true" />
      <Badge variant="success" size="sm">
        Step completed
      </Badge>
      <Text small className="font-medium">
        {currentStep.title} is complete
      </Text>
      <Text muted small className="max-w-sm">
        {message}
      </Text>
    </div>
  );

  const waitingFor = (title: string, message: string): JSX.Element => {
    if (completionAcknowledgementStep === currentStepIndex) {
      return stepCompleted("Moving to the next step…");
    }
    if (currentStep.complete) {
      return stepCompleted("You can review this step or continue when ready.");
    }
    return (
      <div className="border-border bg-muted/30 flex min-h-48 flex-col items-center justify-center gap-3 border px-6 text-center">
        <Spinner className="text-muted-foreground mr-0 size-5" />
        <Text small className="font-medium">
          {title}
        </Text>
        <Text muted small className="max-w-sm">
          {message}
        </Text>
      </div>
    );
  };

  const showStep = (): JSX.Element => {
    switch (currentStepIndex) {
      case 0:
        return (
          <>
            <Text muted small>
              Follow the {activeClient.label} steps below to install Platform
              MCP and sign in. This step finishes when your agent connects to
              Platform MCP successfully.
            </Text>
            <PlatformMCPInstallWalkthrough
              initialClient={activeClient.id}
              initialMethod={installMethod}
              mcpUrl={state.mcpUrl}
              allowMethodSelection={false}
            />
            {waitingFor(
              "Waiting for sign-in",
              `Finish the browser sign-in, then return here while ${activeClient.label} connects to Platform MCP.`,
            )}
          </>
        );
      case 1:
        return (
          <>
            <Text muted small>
              Your agent is connected. Send it this prompt to add an MCP server
              from the reviewed catalog or from a URL.
            </Text>
            <CopyValue
              label="Suggested prompt"
              value={starterPrompt(
                currentProjectSlug,
                installMethod === "marketplace",
              )}
            />
            {waitingFor(
              "Waiting for an MCP server",
              "This step completes when an MCP server is added to a project you can see, from your agent or from the dashboard.",
            )}
          </>
        );
      case 2:
        return (
          <>
            <Text muted small>
              Some MCP servers need their own sign-in or API key before they can
              work. Always enter those details in the browser, never in your
              agent&apos;s chat.
            </Text>
            {waitingFor(
              "Waiting for the MCP to be ready",
              "If a browser page opens, finish the requested sign-in or setup there. Then return to your agent so it can check the connection.",
            )}
            {showServerSetup && serverSettingsHref && (
              <Alert className="p-5">
                <div className="space-y-4">
                  <div>
                    <AlertTitle>{state.server?.name} needs setup</AlertTitle>
                    <AlertDescription>
                      Its last check did not pass. Finish its sign-in or
                      credentials on the server's settings page, then ask your
                      agent to check it again. Never enter those details in
                      chat.
                    </AlertDescription>
                  </div>
                  <Button asChild>
                    <Link to={serverSettingsHref}>Open server settings</Link>
                  </Button>
                </div>
              </Alert>
            )}
          </>
        );
      default:
        return state.plugin ? (
          <Alert>
            <div>
              <AlertTitle>Setup complete</AlertTitle>
              <AlertDescription>
                {state.server?.name} is in the {state.plugin.name} plugin.
                {state.plugin.awaitingManualSync
                  ? " Its auto sync is off, so people get it after the project is synced."
                  : ""}
              </AlertDescription>
            </div>
          </Alert>
        ) : (
          <>
            <Text muted small>
              {state.readinessState === "ready"
                ? "The server works for you."
                : "The server has not been checked yet. If it needs a sign-in or credentials, finish them on its settings page."}{" "}
              To give it to other people, your agent can add it to one of the
              project&apos;s plugins.
            </Text>
            {state.readinessState !== "ready" && serverSettingsHref && (
              <Button asChild variant="secondary" className="w-fit">
                <Link to={serverSettingsHref}>Open server settings</Link>
              </Button>
            )}
            {waitingFor(
              "Waiting for the server to be shared",
              "This step completes when the server is in a plugin.",
            )}
          </>
        );
    }
  };

  return (
    <>
      <SheetHeader className="sr-only">
        <SheetTitle>Set up Platform MCP</SheetTitle>
        <SheetDescription>
          Complete Platform MCP setup one lifecycle step at a time, or skip
          steps you do not need.
        </SheetDescription>
      </SheetHeader>
      <div className="flex items-center gap-1.5 px-6 pt-6 pr-14">
        {Array.from({ length: totalStepCount }, (_, index) => {
          const lifecycleIndex = index - primerStepCount;
          const isCurrent = lifecycleIndex === currentStepIndex;
          const isComplete =
            index < primerStepCount ||
            (lifecycleIndex >= 0 && steps[lifecycleIndex]?.complete);
          const canNavigate =
            lifecycleIndex >= 0 && lifecycleIndex <= currentStepIndex;

          return (
            <button
              key={index}
              type="button"
              disabled={isAcknowledgingCompletion || !canNavigate}
              onClick={() => setCurrentStepIndex(lifecycleIndex)}
              className={cn(
                "h-1 rounded-full transition-all",
                isCurrent
                  ? "bg-foreground w-6"
                  : isComplete || lifecycleIndex < currentStepIndex
                    ? canNavigate
                      ? "bg-foreground/40 hover:bg-foreground/60 w-4 cursor-pointer"
                      : "bg-foreground/40 w-4 cursor-not-allowed"
                    : "bg-border w-4 cursor-not-allowed",
              )}
              aria-label={`Step ${index + 1}${lifecycleIndex >= 0 ? `: ${steps[lifecycleIndex]?.title}` : ""}${isComplete ? ", complete" : skippedSteps.has(lifecycleIndex) ? ", skipped" : ""}`}
            />
          );
        })}
        <span className="text-muted-foreground ml-auto text-[11px] tabular-nums">
          {currentStepIndex + primerStepCount + 1}/{totalStepCount}
        </span>
      </div>
      <div className="flex-1 overflow-y-auto">
        <div className="px-6 pt-6 pb-10">
          <p className="text-eyebrow">
            Step {currentStepIndex + primerStepCount + 1}
          </p>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h2 className="text-display-xs font-thin">{currentStep.title}</h2>
            {currentStep.complete ? (
              <Badge variant="success" size="sm">
                Complete
              </Badge>
            ) : currentStepSkipped ? (
              <Badge variant="neutral" size="sm">
                Skipped
              </Badge>
            ) : null}
          </div>
          <div className="mt-5 space-y-5">
            {currentStepSkipped && !currentStep.complete && (
              <Text muted small>
                Skipped for this guide. You can still complete this step later.
              </Text>
            )}
            {showStep()}
          </div>
        </div>
      </div>
      <SheetFooter className="border-border flex-row items-center justify-between border-t px-6 py-4">
        <Button
          variant="tertiary"
          disabled={isMutating || isAcknowledgingCompletion}
          onClick={() => {
            if (currentStepIndex === 0) {
              onBackToInstallMethod();
            } else {
              setCurrentStepIndex((index) => index - 1);
            }
          }}
        >
          <Button.LeftIcon>
            <ArrowLeft className="h-3 w-3" />
          </Button.LeftIcon>
          <Button.Text>Back</Button.Text>
        </Button>
        <div className="flex items-center gap-2">
          {!currentStep.complete && !currentStepSkipped && (
            <Button
              variant="tertiary"
              disabled={isMutating || isAcknowledgingCompletion}
              onClick={() => {
                setSkippedSteps((previous) =>
                  new Set(previous).add(currentStepIndex),
                );
                if (currentStepIndex === steps.length - 1) {
                  onDone();
                } else {
                  setCurrentStepIndex((index) => index + 1);
                }
              }}
            >
              <Button.Text>
                {currentStepIndex === steps.length - 1
                  ? "Skip and finish guide"
                  : "Skip this step"}
              </Button.Text>
            </Button>
          )}
          {currentStepIndex === steps.length - 1 &&
          (currentStep.complete || currentStepSkipped) ? (
            <Button
              disabled={isMutating || isAcknowledgingCompletion}
              onClick={onDone}
            >
              <Button.Text>
                {hasUnfinishedSkips ? "Finish guide" : "Done"}
              </Button.Text>
            </Button>
          ) : (
            <Button
              disabled={
                isMutating ||
                isAcknowledgingCompletion ||
                (!currentStep.complete && !currentStepSkipped) ||
                currentStepIndex === steps.length - 1
              }
              onClick={() => setCurrentStepIndex((index) => index + 1)}
            >
              <Button.Text>Next</Button.Text>
            </Button>
          )}
        </div>
      </SheetFooter>
    </>
  );
}

function PlatformMCPLoading(): JSX.Element {
  return (
    <div aria-label="Loading Platform MCP" className="mt-3 space-y-4">
      <Skeleton className="h-7 w-44" />
      <Skeleton className="h-4 w-full max-w-2xl" />
      <Skeleton className="h-40 w-full" />
    </div>
  );
}
