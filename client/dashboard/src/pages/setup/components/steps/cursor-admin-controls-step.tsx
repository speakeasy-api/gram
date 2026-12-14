import { useState } from "react";
import { usePublishStatus } from "@gram/client/react-query/publishStatus";
import { JourneyStepsEnabledContext } from "../journey-steps";
import { PublishObservabilitySection } from "../publish-observability-section";
import { StepContainer } from "../step-container";
import { StepSection } from "../step-section";
import { EnableLoggingSection } from "../enable-logging-section";
import { MarketplaceSection } from "../marketplace-section";
import { marketplaceHoldBacks } from "../marketplace-status";
import { ConfirmTrafficSection } from "../confirm-traffic-section";
import { isCursorSource } from "../hook-event-sources";
import { PlatformSetupFlow } from "../platform-setup-flow";
import { platformStatusBadge } from "../platform-status-badge";
import type { PlatformSetupStatus } from "../../types";

interface CursorAdminControlsStepProps {
  onComplete: () => void;
}

function CursorObservabilitySections({
  heldBack,
  orgHeldBack,
}: {
  heldBack?: string;
  orgHeldBack?: string;
}): JSX.Element {
  const [status, setStatus] = useState<PlatformSetupStatus>("not_started");
  const { data: publishStatus } = usePublishStatus(undefined, undefined, {
    throwOnError: false,
  });
  const published = publishStatus?.observabilityPublished === true;
  return (
    <>
      <PublishObservabilitySection
        index={3}
        publishedHint="Continue with the optional observability setup below."
      />
      <StepSection
        index={4}
        slug="cursor-observability"
        title="Set up Cursor observability"
        description="On Cursor Teams or Enterprise, import the repo through the team marketplace and choose an installation mode; import alone does not install the plugin for everyone. On an individual plan, each person installs a local copy. Verify hook events after setup."
        complete={status === "complete"}
        aside={platformStatusBadge(status)}
      >
        <PlatformSetupFlow
          platformId="cursor"
          status={status}
          onStatusChange={setStatus}
          heldBack={
            published
              ? heldBack
              : "Enable and publish the observability plugin above first."
          }
          orgHeldBack={orgHeldBack}
        />
      </StepSection>

      <EnableLoggingSection index={5} optional />

      <ConfirmTrafficSection
        index={6}
        optional
        description="Run any tool in Cursor. Confirm its events actually arrive here; installation alone does not prove delivery."
        matchesSource={isCursorSource}
      />
    </>
  );
}

export function CursorAdminControlsStep({
  onComplete,
}: CursorAdminControlsStepProps): JSX.Element {
  const [observability, setObservability] = useState(false);
  const [observabilityStarted, setObservabilityStarted] = useState(false);
  const { data: publishStatus } = usePublishStatus(undefined, undefined, {
    throwOnError: false,
  });
  const { heldBack, orgHeldBack } = marketplaceHoldBacks(publishStatus);
  return (
    <StepContainer
      title="Set up Cursor admin controls"
      description="On Cursor Teams or Enterprise, an admin imports the marketplace and chooses installation modes for approved MCP plugins. Observability is a separate opt-in below; the default rollout does not install capture hooks or require a Hooks API key."
      onContinue={onComplete}
    >
      <div className="space-y-8">
        <MarketplaceSection
          index={1}
          requiresCollaborators
          description="Cursor imports approved MCP plugins from your marketplace's GitHub repo."
          publishedHint="Import this repo when Cursor asks for the team marketplace repository."
        />
        <StepSection
          index={2}
          slug="connect-cursor"
          title="Connect Cursor"
          description="Importing a marketplace makes plugins available; choose installation modes separately for the intended audience."
        >
          {(heldBack ?? orgHeldBack) ? (
            <p>{heldBack ?? orgHeldBack}</p>
          ) : (
            <ol className="list-decimal space-y-3 pl-5">
              <li>
                Sign in to cursor.com/dashboard as a team admin. Open Plugins
                &amp; MCPs → Team Marketplaces → Add Marketplace → Import from
                Repo and use the published repository URL above. The importing
                account needs repository access.
              </li>
              <li>
                If no approved MCP plugin has been released yet, continue to
                Distribute MCP servers and publish one, then return here.
                Refresh the team marketplace before selecting plugins or
                verifying access.
              </li>
              <li>
                Select only approved MCP plugins. Required keeps a plugin
                installed; Default On allows users to opt out; Default Off lets
                users install it themselves. Leave the observability plugin
                unselected for an MCP-only rollout.
              </li>
              <li>
                For automatic updates, install the Cursor GitHub App on the
                repository and enable Auto Refresh; otherwise refresh manually
                after publishing.
              </li>
              <li>
                Verify the approved MCP tools are available to the intended
                users. On an individual plan, each user installs approved MCP
                plugins separately.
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
            Also set up optional Cursor observability
          </label>
          <p className="text-muted-foreground text-sm">
            Opting in reveals the existing observability-plugin and hooks setup,
            logging, and event-delivery checks. It may provision observability
            credentials.
          </p>
        </StepSection>
        {observabilityStarted ? (
          <JourneyStepsEnabledContext.Provider value={observability}>
            <div hidden={!observability}>
              <CursorObservabilitySections
                heldBack={heldBack}
                orgHeldBack={orgHeldBack}
              />
            </div>
          </JourneyStepsEnabledContext.Provider>
        ) : null}
      </div>
    </StepContainer>
  );
}
