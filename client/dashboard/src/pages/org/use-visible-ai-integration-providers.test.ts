import { describe, expect, it } from "vitest";
import { AI_INTEGRATION_PROVIDERS } from "./ai-integration-providers";
import {
  aiIntegrationProviderRows,
  filterVisibleAIIntegrationProviders,
} from "./use-visible-ai-integration-providers";

const ids = (enabled: boolean) =>
  filterVisibleAIIntegrationProviders(AI_INTEGRATION_PROVIDERS, enabled).map(
    (provider) => provider.provider,
  );

describe("filterVisibleAIIntegrationProviders", () => {
  it("keeps Cursor last with either Gemini visibility setting", () => {
    for (const enabled of [false, true]) {
      expect(ids(enabled).at(-1)).toBe("cursor");
      expect(ids(enabled)[0]).toBe("anthropic_compliance");
    }
  });

  it("hides Gemini while its import flag is off", () => {
    expect(ids(false)).not.toContain("gemini_compliance");
    expect(ids(false)).toHaveLength(AI_INTEGRATION_PROVIDERS.length - 1);
  });

  it("shows every provider when the flag is on", () => {
    expect(ids(true)).toEqual(
      AI_INTEGRATION_PROVIDERS.map((provider) => provider.provider),
    );
  });
});

describe("aiIntegrationProviderRows", () => {
  const deleteOnly = (enabled: boolean) =>
    aiIntegrationProviderRows(AI_INTEGRATION_PROVIDERS, enabled)
      .filter((row) => row.deleteOnly)
      .map((row) => row.provider.provider);

  it("keeps Gemini as a delete-only row while its import flag is off", () => {
    expect(deleteOnly(false)).toEqual(["gemini_compliance"]);
    expect(
      aiIntegrationProviderRows(AI_INTEGRATION_PROVIDERS, false),
    ).toHaveLength(AI_INTEGRATION_PROVIDERS.length);
  });

  it("shows every row in full when the flag is on", () => {
    expect(deleteOnly(true)).toEqual([]);
  });
});
