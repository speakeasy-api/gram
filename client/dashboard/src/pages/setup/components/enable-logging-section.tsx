import { Link } from "react-router";
import { useProductFeatures } from "@gram/client/react-query/productFeatures.js";
import { LogDataRetentionBanner } from "@/components/observe/LoggingPageHeader";
import { Button } from "@/components/ui/Button";
import { useOrganization } from "@/contexts/Auth";
import { useOrgRoutes } from "@/routes";
import { EnableLoggingAndSessionCaptureSetting } from "./enable-logging-and-session-capture-setting";
import { SessionAuditAccessSetting } from "./session-audit-access-setting";
import { StepSection } from "./step-section";

interface EnableLoggingSectionProps {
  index: number;
  optional?: boolean;
}

// Logging is needed to inspect captured traffic, not to distribute MCP plugins.
// Admin rollout cards can present this as an optional observability step.
export function EnableLoggingSection({
  index,
  optional = false,
}: EnableLoggingSectionProps): JSX.Element {
  const organization = useOrganization();
  const orgRoutes = useOrgRoutes();
  const features = useProductFeatures(
    { organizationId: organization.id },
    undefined,
    { throwOnError: false },
  );
  const featuresLoading = features.isLoading;
  const featuresFailed =
    !featuresLoading && Boolean(features.error || !features.data);
  // Read straight from the query rather than remembering what the switch last
  // reported: it invalidates product features after every write, failed ones
  // included, so the server is always about to answer. An optimistic copy
  // would outlive a failed write, an admin disabling a feature elsewhere, or
  // an organization switch, and leave the step checked when it is not.
  const enabled =
    features.data?.logsEnabled === true &&
    features.data?.toolIoLogsEnabled === true &&
    features.data?.sessionCaptureEnabled === true;

  return (
    <StepSection
      index={index}
      slug="enable-logging"
      title="Enable logging"
      badge={optional ? "Optional" : undefined}
      description={
        optional
          ? "Optional observability: record tool calls, I/O, and agent sessions. This is not required for the admin rollout."
          : "Record tool calls, I/O, and agent sessions. Nothing below can show traffic until this is on."
      }
      complete={enabled}
    >
      <div className="space-y-4">
        <LogDataRetentionBanner />
        <div className="border-border bg-card border p-4">
          <EnableLoggingAndSessionCaptureSetting />
        </div>
        {/* Recording sessions is one thing; being able to read the ones you
            record is another, and the second is what the cards below go on to
            ask for. So the permission is raised the moment the recording is
            switched on, not at the step that fails without it. */}
        {enabled ? <SessionAuditAccessSetting /> : null}
        <p className="text-muted-foreground text-sm">
          You can always edit these settings later in{" "}
          <Link
            to={orgRoutes.logs.href()}
            className="underline underline-offset-2"
          >
            Logging &amp; Telemetry
          </Link>
          .
        </p>
        {featuresFailed ? (
          <div
            className="border-border border p-4"
            role="alert"
            aria-live="polite"
          >
            <p className="text-destructive text-sm">
              Couldn&apos;t load the current logging setting.
            </p>
            <Button
              variant="secondary"
              size="sm"
              className="mt-3"
              disabled={features.isFetching}
              onClick={() => void features.refetch()}
            >
              {features.isFetching ? "Retrying…" : "Retry"}
            </Button>
          </div>
        ) : null}
      </div>
    </StepSection>
  );
}
