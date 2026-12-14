import { usePublishStatus } from "@gram/client/react-query/publishStatus";
import { useState } from "react";
import {
  DeviceAgentInstallStep,
  DeviceAgentOsPicker,
  type DeviceAgentOs,
} from "@/pages/device-agent/device-agent-setup";
import { StepContainer } from "../step-container";
import { StepSection } from "../step-section";
import { EnableLoggingSection } from "../enable-logging-section";
import { PublishObservabilitySection } from "../publish-observability-section";
import { MarketplaceSection } from "../marketplace-section";
import { ConfirmTrafficSection } from "../confirm-traffic-section";
import { isOtherPlatformSource } from "../hook-event-sources";
import { MdmRolloutTable } from "../mdm-rollout-table";
import { MdmRolloutRequirements } from "../mdm-rollout-requirements";

interface InstrumentAgentsStepProps {
  onComplete: () => void;
}

export function InstrumentAgentsStep({
  onComplete,
}: InstrumentAgentsStepProps): JSX.Element {
  const { data: publishStatus } = usePublishStatus(undefined, undefined, {
    throwOnError: false,
  });
  const published = publishStatus?.observabilityPublished === true;
  const [os, setOs] = useState<DeviceAgentOs>("macos");

  return (
    <StepContainer
      title="Set up observability in other platforms"
      description="Turn logging on, enable and publish the observability plugin, install the Speakeasy device agent, and confirm events arrive. The agent installs the observability plugin and the MCP servers you distribute into Claude Code, Cursor, OpenAI Codex, GitHub Copilot, and the other coding assistants on each machine, on any plan. It cannot reach Claude Cowork; use Set up Claude Desktop observability for Cowork capture."
      onContinue={onComplete}
    >
      <div className="space-y-8">
        <EnableLoggingSection index={1} />

        <PublishObservabilitySection
          index={2}
          publishedHint="The device agent can now install it from your marketplace."
        />

        <MarketplaceSection
          index={3}
          description="The device agent installs the observability plugin from your marketplace, and servers you distribute later are published there too."
        />

        {published ? (
          <>
            <StepSection
              index={4}
              slug="download-installer"
              title="Download installer"
              description="Pick the platform you're installing on. To cover a whole fleet, the MDM rollout in the next step does this on every managed machine."
            >
              <div className="space-y-4">
                <DeviceAgentOsPicker value={os} onChange={setOs} />
                <div className="border-border bg-card border p-5">
                  <DeviceAgentInstallStep os={os} />
                </div>
              </div>
            </StepSection>

            <StepSection
              index={5}
              slug="mdm-rollout"
              title="MDM rollout"
              badge="Recommended"
              badgeVariant="success"
              description="Push the installer to every managed machine through your MDM, with identity set centrally so nobody enrolls by hand. Each guide opens in a new tab."
            >
              <div className="space-y-6">
                <MdmRolloutRequirements />
                <MdmRolloutTable />
              </div>
            </StepSection>

            <ConfirmTrafficSection
              index={6}
              description="Run any tool in a coding assistant on a machine with the agent installed. Its events show up here once the hooks are active. Claude Code events are confirmed under Set up Anthropic admin controls."
              matchesSource={isOtherPlatformSource}
            />
          </>
        ) : (
          <p className="text-muted-foreground text-sm">
            Enable and publish the observability plugin above before installing
            the device agent or verifying events.
          </p>
        )}
      </div>
    </StepContainer>
  );
}
