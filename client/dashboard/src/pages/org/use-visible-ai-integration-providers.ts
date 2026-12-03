import { useMemo } from "react";
import { useFeatureFlag } from "@/hooks/useFeatureFlag";
import { FEATURE_FLAGS } from "@/lib/featureFlags";
import {
  AI_INTEGRATION_PROVIDERS,
  type AIIntegrationProvider,
} from "./ai-integration-providers";

// Providers hidden until their rollout flag is on. Gemini stays hidden while
// its import is rebuilt to work without an uploaded service account key; the
// server refuses its setup calls under the same flag.
const GEMINI_PROVIDER = "gemini_compliance";

export function filterVisibleAIIntegrationProviders<
  T extends AIIntegrationProvider,
>(providers: readonly T[], geminiEnabled: boolean): T[] {
  return providers.filter(
    (provider) => geminiEnabled || provider.provider !== GEMINI_PROVIDER,
  );
}

// useGeminiImportVisible is the one visibility decision for Gemini setup,
// shared by AI Integrations and onboarding. Only an explicit on shows it:
// loading, missing, error and off all hide it, as the server does.
export function useGeminiImportVisible(): boolean {
  return (
    useFeatureFlag(FEATURE_FLAGS.geminiConversationsImport).status === "enabled"
  );
}

// A provider row on AI Integrations. deleteOnly rows show only a saved
// connection's Delete action: an admin can always remove a stored key, even
// while setup for that provider is turned off.
export type AIIntegrationProviderRow<T extends AIIntegrationProvider> = {
  provider: T;
  deleteOnly: boolean;
};

export function aiIntegrationProviderRows<T extends AIIntegrationProvider>(
  providers: readonly T[],
  geminiEnabled: boolean,
): AIIntegrationProviderRow<T>[] {
  return providers.map((provider) => ({
    provider,
    deleteOnly: !geminiEnabled && provider.provider === GEMINI_PROVIDER,
  }));
}

export function useAIIntegrationProviderRows(): AIIntegrationProviderRow<AIIntegrationProvider>[] {
  const geminiEnabled = useGeminiImportVisible();
  return useMemo(
    () => aiIntegrationProviderRows(AI_INTEGRATION_PROVIDERS, geminiEnabled),
    [geminiEnabled],
  );
}
