import { Link } from "react-router";
import { useMemo } from "react";
import { usePublishStatus } from "@gram/client/react-query/publishStatus";
import { getCoworkDistributionSteps } from "../../setup-data";
import { MarketplaceSection } from "../marketplace-section";
import { marketplaceHoldBacks } from "../marketplace-status";
import { PlatformStepList } from "../platform-step-list";
import { StepContainer } from "../step-container";
import { StepSection } from "../step-section";

interface ClaudePluginRegistrationStepProps {
  onComplete: () => void;
}

export function ClaudePluginRegistrationStep({
  onComplete,
}: ClaudePluginRegistrationStepProps): JSX.Element {
  const { data: publishStatus } = usePublishStatus(undefined, undefined, {
    throwOnError: false,
  });
  // Claude.ai syncs the repo through its own GitHub App, so the steps wait on a
  // published marketplace that a collaborator can grant access to.
  const { heldBack, orgHeldBack } = marketplaceHoldBacks(publishStatus);
  const registration = useMemo(() => getCoworkDistributionSteps(), []);

  return (
    <StepContainer
      title="Distribute MCP servers to Claude Desktop"
      description="Publish your marketplace and approve its MCP plugins for Cowork in Claude Desktop. Needs an Owner or Primary Owner on Team or Enterprise. This does not configure connectors for Claude Chat or enable conversation capture."
      onContinue={onComplete}
    >
      <div className="space-y-8">
        <p className="text-muted-foreground text-sm">
          Organization-approved plugins make MCP servers available in Cowork,
          not Claude Chat. A copy the device agent installs isn't used by
          Cowork. Users may still need to sign in to each MCP server or supply
          its credentials. This task does not require the observability plugin,
          telemetry egress, or moving every conversation into Cowork. For
          optional conversation capture, use{" "}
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
          requiresCollaborators
          description="Claude.ai syncs your approved MCP plugins from your marketplace's GitHub repo."
          publishedHint="Select this repo when Claude.ai asks which repository to sync."
        />

        <StepSection
          index={2}
          slug="register-plugins"
          title="Register MCP plugins in Claude.ai"
          description="Sync the marketplace and set access for approved MCP plugins."
        >
          <PlatformStepList
            platformId="claude-cowork"
            steps={registration}
            heldBack={heldBack ?? orgHeldBack}
          />
        </StepSection>
      </div>
    </StepContainer>
  );
}
