import { Link } from "react-router";
import { useMemo, useState } from "react";
import { useMarketplaceSettings } from "@gram/client/react-query/marketplaceSettings";
import { usePublishStatus } from "@gram/client/react-query/publishStatus";
import {
  getCoworkTeamSteps,
  getClaudeCodeTelemetryStep,
} from "../../setup-data";
import { JourneyStepsEnabledContext } from "../journey-steps";
import { PublishObservabilitySection } from "../publish-observability-section";
import { StepContainer } from "../step-container";
import { StepSection } from "../step-section";
import { EnableLoggingSection } from "../enable-logging-section";
import { MarketplaceSection } from "../marketplace-section";
import { marketplaceHoldBacks } from "../marketplace-status";
import { ConfirmTrafficSection } from "../confirm-traffic-section";
import { OrganizationGatewayConnectorSection } from "../organization-gateway-section";
import { isAnthropicSource } from "../hook-event-sources";
import { usePlatformApiKeys } from "../platform-setup-values";
import { PlatformSetupFlow } from "../platform-setup-flow";
import { PlatformStepList } from "../platform-step-list";
import { platformStatusBadge } from "../platform-status-badge";
import type { PlatformSetupStatus } from "../../types";

interface AnthropicAdminControlsStepProps {
  onComplete: () => void;
}

// Mount lazily at first opt-in, then keep the key and setup state while hidden.
function AnthropicObservabilitySections({
  heldBack,
}: {
  heldBack?: string;
}): JSX.Element {
  const apiKeys = usePlatformApiKeys({ shareAnthropicKey: true });
  const [claudeCodeStatus, setClaudeCodeStatus] =
    useState<PlatformSetupStatus>("not_started");
  const telemetry = useMemo(() => getClaudeCodeTelemetryStep(), []);
  const { monitoring } = useMemo(() => getCoworkTeamSteps(), []);
  const { data: publishStatus } = usePublishStatus(undefined, undefined, {
    throwOnError: false,
  });
  const published = publishStatus?.observabilityPublished === true;
  return (
    <>
      <StepSection
        index={4}
        slug="claude-code-native-telemetry"
        title="Set up native Claude Code telemetry"
        badge="Optional"
      >
        <PlatformStepList
          platformId="claude"
          steps={[telemetry]}
          apiKeys={apiKeys}
        />
      </StepSection>
      <PublishObservabilitySection
        index={5}
        publishedHint="Continue with the optional observability setup below."
      />
      <p className="text-muted-foreground text-sm">
        One Hooks API key is generated automatically and used for both Claude
        Code and Cowork.
      </p>
      <StepSection
        index={6}
        slug="claude-code-observability"
        title="Set up Claude Code observability"
        description="On Team or Enterprise, an Owner or Primary Owner configures Claude.ai server-managed settings for eligible signed-in Claude Code sessions. Endpoint-managed policy files and MDM are separate mechanisms. Personal setup uses each developer's user settings, which higher-precedence policy can override. Start a new session and verify logs, metrics, and beta traces."
        complete={claudeCodeStatus === "complete"}
        aside={platformStatusBadge(claudeCodeStatus)}
      >
        <PlatformSetupFlow
          apiKeys={apiKeys}
          platformId="claude"
          status={claudeCodeStatus}
          onStatusChange={setClaudeCodeStatus}
          heldBack={
            published
              ? heldBack
              : "Enable and publish the observability plugin above first."
          }
        />
      </StepSection>

      <StepSection
        index={7}
        slug="connect-cowork"
        title="Turn on Cowork monitoring"
        badge="Optional"
        description="Optional: sends Cowork usage, tokens and cost to Speakeasy. This is not required to distribute MCP plugins or capture conversations."
      >
        <PlatformStepList
          platformId="claude-cowork"
          steps={[monitoring]}
          apiKeys={apiKeys}
        />
      </StepSection>

      <EnableLoggingSection index={8} optional />

      <ConfirmTrafficSection
        index={9}
        optional
        description="Run a tool in Claude Code and check its events arrive here."
        callout={{
          title: "Check Cowork in Agent Sessions",
          body: "Cowork conversations don't appear in this list. Look for them in Agent Sessions after Claude's first reply.",
        }}
        matchesSource={isAnthropicSource}
      />
    </>
  );
}

export function AnthropicAdminControlsStep({
  onComplete,
}: AnthropicAdminControlsStepProps): JSX.Element {
  const [observability, setObservability] = useState(false);
  const [observabilityStarted, setObservabilityStarted] = useState(false);
  const { data: publishStatus } = usePublishStatus(undefined, undefined, {
    throwOnError: false,
  });
  const { data: marketplaceSettings } = useMarketplaceSettings(
    undefined,
    undefined,
    { throwOnError: false },
  );
  const marketplaceName = marketplaceSettings?.effectiveName;
  const { heldBack } = marketplaceHoldBacks(publishStatus);
  return (
    <StepContainer
      title="Set up Anthropic admin controls"
      description="On Team or Enterprise, an Owner or Primary Owner configures Claude Code server-managed settings for approved MCP plugins. Distribute MCP servers to Claude Desktop is a separate, manually completed task; optional conversation capture lives in Set up Claude Desktop observability. Monitoring is off in this walkthrough unless you opt in below."
      onContinue={onComplete}
    >
      <div className="space-y-8">
        <p className="text-muted-foreground text-sm">
          For optional Cowork conversation capture, use{" "}
          <Link
            to="?task=claude-instructions"
            className="underline underline-offset-2"
          >
            Set up Claude Desktop observability
          </Link>
          .
        </p>
        <MarketplaceSection
          index={1}
          description="Claude Code's server-managed settings reference your marketplace's URL."
        />
        <StepSection
          index={2}
          slug="connect-claude-code"
          title="Connect Claude Code"
          description="Register your marketplace and select only approved MCP plugins. This does not require a Hooks API key, telemetry settings, or the observability plugin."
        >
          {heldBack ? (
            <p>{heldBack}</p>
          ) : (
            <ol className="list-decimal space-y-3 pl-5">
              <li>
                As an Owner or Primary Owner, open Claude.ai → Admin settings →
                Claude Code → Managed settings.
              </li>
              <li>
                Merge your published marketplace into extraKnownMarketplaces
                using its exact marketplace.json name and marketplace URL. Keep
                the token-bearing URL private.
                <p className="mt-2 text-sm">
                  Marketplace name:{" "}
                  {marketplaceName ? (
                    <code>{marketplaceName}</code>
                  ) : (
                    "Loading the exact marketplace name; wait before saving settings."
                  )}
                </p>
                <code className="mt-2 block break-all text-xs">
                  {publishStatus?.marketplaceUrl}
                </code>
              </li>
              <li>
                If no approved MCP plugin has been released yet, continue to
                Distribute MCP servers and publish one, then return here.
                Refresh the marketplace before selecting plugins or verifying
                access.
              </li>
              <li>
                In enabledPlugins, enable only the approved MCP plugin IDs from
                that marketplace, using plugin-name@marketplace-name. Do not
                select the observability plugin for an MCP-only rollout.
              </li>
              <li>
                Save the settings, start a new eligible signed-in Claude Code
                session, and verify the approved MCP tools are available.
                Endpoint-managed policies and personal settings are separate
                paths.
              </li>
            </ol>
          )}
          <label className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              checked={observability}
              onChange={(event) => {
                setObservability(event.target.checked);
                if (event.target.checked) setObservabilityStarted(true);
              }}
            />
            Also set up optional Anthropic observability
          </label>
          <p className="text-muted-foreground text-sm">
            Opting in reveals the existing telemetry and hooks configuration,
            logging, Cowork monitoring, and event-delivery checks. It can
            generate a Hooks API key.
          </p>
        </StepSection>
        <StepSection
          index={3}
          slug="connect-organization-gateway"
          title="Add the Organization Gateway to Claude"
          badge="Optional"
          description="The Organization Gateway gives each person every MCP server they can reach at one URL. On Team or Enterprise, an Owner adds it once as an organization connector; on Pro or Max, each person adds it as a custom connector. Its URL appears once an admin has reviewed MCP assignments and turned the gateway on."
        >
          <OrganizationGatewayConnectorSection />
        </StepSection>
        {observabilityStarted ? (
          <JourneyStepsEnabledContext.Provider value={observability}>
            <div hidden={!observability}>
              <AnthropicObservabilitySections heldBack={heldBack} />
            </div>
          </JourneyStepsEnabledContext.Provider>
        ) : null}
      </div>
    </StepContainer>
  );
}
