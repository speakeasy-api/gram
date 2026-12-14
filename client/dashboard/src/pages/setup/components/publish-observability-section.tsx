import { useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useUpdateMarketplaceSettingsMutation } from "@gram/client/react-query/updateMarketplaceSettings";
import { invalidateAllMarketplaceSettings } from "@gram/client/react-query/marketplaceSettings";
import { usePublishPluginsMutation } from "@gram/client/react-query/publishPlugins";
import {
  usePublishStatus,
  invalidateAllPublishStatus,
} from "@gram/client/react-query/publishStatus";
import { Button } from "@/components/ui/Button";
import { apiErrorMessage } from "@/lib/api-error";
import { isMarketplacePublished } from "./marketplace-status";
import { StepSection } from "./step-section";

/** Explicit opt-in shared by Cowork capture and device-agent observability. */
export function PublishObservabilitySection({
  index,
  onPublished,
  publishedHint,
}: {
  index: number;
  onPublished?: () => void;
  publishedHint: string;
}): JSX.Element {
  const queryClient = useQueryClient();
  const { data: publishStatus, refetch: refetchPublishStatus } =
    usePublishStatus(undefined, undefined, {
      throwOnError: false,
    });
  const updateSettings = useUpdateMarketplaceSettingsMutation();
  const publish = usePublishPluginsMutation();
  const publishing = useRef(false);
  const [pending, setPending] = useState(false);
  const published = publishStatus?.observabilityPublished === true;
  const [publishError, setPublishError] = useState<string>();
  const enableAndPublish = async () => {
    if (publishing.current) return;
    publishing.current = true;
    setPending(true);
    setPublishError(undefined);
    try {
      // Patch only this opt-in: preserve the marketplace name and other settings.
      // This endpoint also republishes an existing marketplace when needed.
      const result = await updateSettings.mutateAsync({
        security: { sessionHeaderGramSession: "" },
        request: {
          updateMarketplaceSettingsRequestBody: { observabilityEnabled: true },
        },
      });
      if (result.hooksUpdateDeferred) {
        throw new Error(
          "The observability plugin update is awaiting rollout approval. Contact support before verifying capture.",
        );
      }
      if (!result.republished && !isMarketplacePublished(publishStatus)) {
        if (!publishStatus) {
          throw new Error(
            "Could not confirm marketplace publication status. Try again.",
          );
        }
        // The status snapshot may be stale. Preserve paused MCP edits even
        // when another administrator has already published the marketplace.
        await publish.mutateAsync({
          security: { sessionHeaderGramSession: "" },
          request: {
            publishPluginsRequestBody: {
              githubUsernames: [],
              includePausedPlugins: false,
            },
          },
        });
      }
      // A successful settings/publication RPC can leave an older pinned release
      // in place. Only a fresh server read can confirm the current artifact.
      const confirmation = await refetchPublishStatus({ throwOnError: true });
      if (
        confirmation.isError ||
        confirmation.data?.observabilityPublished !== true
      ) {
        throw new Error(
          "Could not confirm that the current observability plugin is published. Try again or contact support.",
        );
      }
      onPublished?.();
    } catch (error) {
      setPublishError(
        apiErrorMessage(error) ??
          "Could not publish the observability plugin. Try again.",
      );
    } finally {
      publishing.current = false;
      setPending(false);
      void invalidateAllMarketplaceSettings(queryClient);
      void invalidateAllPublishStatus(queryClient);
    }
  };

  return (
    <StepSection
      index={index}
      slug="publish-observability"
      title="Publish the observability plugin"
      description="MCP-only publishing omits this plugin. Opt in to publish its session-upload credential before installing it. Existing marketplace settings and collaborators are preserved. Publishing alone does not install the plugin or enable session capture."
      complete={published}
    >
      <Button
        variant="secondary"
        disabled={pending}
        onClick={() => void enableAndPublish()}
      >
        {pending
          ? "Publishing observability plugin…"
          : "Enable and publish observability plugin"}
      </Button>
      {published ? (
        <p role="status">Observability plugin published. {publishedHint}</p>
      ) : null}
      {publishError ? <p role="alert">{publishError}</p> : null}
    </StepSection>
  );
}
