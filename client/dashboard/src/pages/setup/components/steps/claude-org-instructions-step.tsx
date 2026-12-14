import { usePublishStatus } from "@gram/client/react-query/publishStatus";
import { useMemo, useState } from "react";
import { Button } from "@/components/ui/Button";
import { PublishObservabilitySection } from "../publish-observability-section";
import { MarketplaceSection } from "../marketplace-section";
import { marketplaceHoldBacks } from "../marketplace-status";
import { getCoworkTeamSteps } from "../../setup-data";
import { EnableLoggingSection } from "../enable-logging-section";
import { PlatformStepList } from "../platform-step-list";
import { StepContainer } from "../step-container";
import { StepSection } from "../step-section";

interface ClaudeOrgInstructionsStepProps {
  onComplete: () => void;
  completionConfirmed?: boolean;
  onRefreshEvidence?: () => Promise<void>;
}

export function ClaudeOrgInstructionsStep({
  onComplete,
  completionConfirmed = false,
  onRefreshEvidence,
}: ClaudeOrgInstructionsStepProps): JSX.Element {
  const { data: publishStatus } = usePublishStatus(undefined, undefined, {
    throwOnError: false,
  });
  const published = publishStatus?.observabilityPublished === true;
  const heldBack = published
    ? undefined
    : "Enable and publish the observability plugin above before configuring or verifying capture.";

  const { orgHeldBack } = marketplaceHoldBacks(publishStatus);

  const [refreshing, setRefreshing] = useState(false);
  const [refreshFailed, setRefreshFailed] = useState(false);
  const [plan, setPlan] = useState<"team" | "enterprise" | null>(null);
  const { observabilityRegistration, instruction, check, verify } = useMemo(
    () => getCoworkTeamSteps(),
    [],
  );

  const refreshEvidence = async () => {
    if (!onRefreshEvidence || refreshing) return;
    setRefreshing(true);
    setRefreshFailed(false);
    try {
      await onRefreshEvidence();
    } catch {
      setRefreshFailed(true);
    } finally {
      setRefreshing(false);
    }
  };

  return (
    <StepContainer
      title="Set up Claude Desktop observability"
      description="Optional conversation capture requires the observability plugin in Cowork. Claude Chat is not captured by this plugin. On Claude Team, the organization instruction below asks Claude to use Cowork from the first message."
      onContinue={onComplete}
      canContinue={completionConfirmed}
    >
      <div className="space-y-8">
        <EnableLoggingSection index={1} />
        <PublishObservabilitySection
          index={2}
          publishedHint="Sync the marketplace in Claude.ai before selecting it below."
        />
        <MarketplaceSection
          index={3}
          requiresCollaborators
          description="Give a GitHub collaborator access so Claude.ai can sync the published observability plugin."
          publishedHint="Sync this marketplace in Claude.ai after publishing the observability plugin."
        />
        <StepSection
          index={4}
          slug="enable-observability"
          title="Enable conversation capture in Cowork"
          description="After publishing and syncing the observability plugin above, require it and allow its session uploads. Distributing approved MCP servers is optional and does not enable capture."
        >
          <PlatformStepList
            platformId="claude-cowork"
            steps={observabilityRegistration}
            heldBack={heldBack ?? orgHeldBack}
          />
        </StepSection>

        <StepSection
          index={5}
          slug="add-org-instruction"
          title="Choose your Claude plan"
          description="Both Team and Enterprise can capture Cowork sessions. The organization redirect instruction is for Claude Team only."
        >
          <fieldset className="space-y-2">
            <legend className="text-sm">Claude plan</legend>
            {(["team", "enterprise"] as const).map((value) => (
              <label key={value} className="flex items-center gap-2 text-sm">
                <input
                  type="radio"
                  name="claude-capture-plan"
                  value={value}
                  checked={plan === value}
                  onChange={() => setPlan(value)}
                />
                {value === "team" ? "Claude Team" : "Claude Enterprise"}
              </label>
            ))}
          </fieldset>
          {plan === "team" ? (
            <PlatformStepList
              platformId="claude-cowork"
              steps={[instruction]}
              heldBack={heldBack}
            />
          ) : null}
          {plan === "enterprise" ? (
            <p className="text-muted-foreground text-sm">
              Start sessions directly in Cowork. Do not add the Claude Team
              organization redirect instruction.
            </p>
          ) : null}
        </StepSection>
        <StepSection
          index={6}
          slug="verify-cowork-capture"
          title="Verify conversation capture"
          description="After starting a new Cowork session, check for its conversation in Speakeasy to unlock completion."
        >
          <PlatformStepList
            platformId="claude-cowork"
            heldBack={heldBack}
            steps={[
              plan === "team"
                ? check
                : {
                    ...verify,
                    description:
                      "Start a new Cowork session and run a tool. Once Claude's reply finishes, confirm the conversation appears in Agent Sessions. If it does not, check that the observability plugin is Required and the egress domains are allowed. Claude Chat sessions are not captured by this plugin.",
                  },
            ]}
          />
          {onRefreshEvidence && !completionConfirmed ? (
            <div className="mt-4 space-y-2">
              <Button
                variant="secondary"
                disabled={refreshing}
                onClick={() => void refreshEvidence()}
              >
                {refreshing
                  ? "Checking for conversation…"
                  : "Check for conversation"}
              </Button>
              {refreshFailed ? (
                <p role="alert">
                  Could not check for a conversation. Try again.
                </p>
              ) : null}
            </div>
          ) : null}
        </StepSection>

        <p className="text-muted-foreground text-sm">
          Policies aren't enforced in Cowork. For usage and cost, turn on Cowork
          monitoring in Set up Anthropic admin controls.
        </p>
      </div>
    </StepContainer>
  );
}
