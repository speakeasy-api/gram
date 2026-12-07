import { AnthropicInferenceIntegrationRow } from "./anthropic-inference-integration-row";
import { SettingsPage } from "@/components/page-templates";
import { AIIntegrationConnectionRow } from "@/pages/org/ai-integration-connection-row";
import { LiteLLMIntegrationRow } from "@/pages/org/litellm-integration-row";
import { useAIIntegrationProviderRows } from "@/pages/org/use-visible-ai-integration-providers";
import { useRBAC } from "@/hooks/useRBAC";

// AI Integrations: one row per provider connection that expands to reveal its
// event and metric streams, each with its own status and pause toggle.
export default function OrgAIIntegrations(): JSX.Element {
  return (
    <SettingsPage
      scope={["org:read", "org:admin"]}
      title="AI Integrations"
      description="Connect AI providers and control the event and metric streams they import. Streams can be paused and resumed independently of the connection."
    >
      <OrgAIIntegrationsInner />
    </SettingsPage>
  );
}

export function OrgAIIntegrationsInner(): JSX.Element {
  const { hasScope } = useRBAC();
  const rows = useAIIntegrationProviderRows();

  return (
    <div className="border-border bg-card divide-border divide-y overflow-hidden border">
      {hasScope("org:admin") ? <AnthropicInferenceIntegrationRow /> : null}
      {hasScope("org:admin") ? <LiteLLMIntegrationRow /> : null}
      {rows.map(({ provider, deleteOnly }) => (
        <AIIntegrationConnectionRow
          key={provider.provider}
          provider={provider}
          deleteOnly={deleteOnly}
        />
      ))}
    </div>
  );
}
