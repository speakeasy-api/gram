import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { onboardingPresets } from "./onboardingPresets";

describe("onboarding presets", () => {
  it("starts every rollout with identity and leaves policies until the end", () => {
    for (const preset of onboardingPresets) {
      expect(preset.stepSlugs[0]).toBe("identity-provider");
      expect(preset.stepSlugs[preset.stepSlugs.length - 1]).toBe(
        "configure-policies",
      );
    }
  });

  it("keeps observability out of distribution rollout presets", () => {
    const observabilitySteps = [
      "enable-logging",
      "anthropic-observability",
      "agent-observability",
      "claude-desktop",
      "claude-org-instructions",
      "additional-agent-config",
    ];
    for (const preset of onboardingPresets) {
      if (preset.id === "coding-agent-observability") continue;
      for (const step of preset.stepSlugs) {
        expect(observabilitySteps, `${preset.id}: ${step}`).not.toContain(step);
      }
    }
  });

  it("offers Claude Desktop distribution without conversation capture", () => {
    const preset = onboardingPresets.find(
      (item) => item.id === "anthropic-enterprise",
    )!;
    expect(preset.stepSlugs).toEqual([
      "identity-provider",
      "anthropic-admin-controls",
      "distribute-servers",
      "claude-plugin-registration",
      "configure-policies",
    ]);
  });

  it("references only steps in the server catalog", () => {
    const catalog = readFileSync(
      resolve("../../server/internal/organizations/setup_tasks.go"),
      "utf8",
    );
    const slugs = new Set(
      [...catalog.matchAll(/Key: "([^"]+)"/g)].map((match) => match[1]),
    );
    for (const preset of onboardingPresets) {
      for (const slug of preset.stepSlugs) {
        expect(slugs.has(slug), `${preset.id}: ${slug}`).toBe(true);
      }
    }
  });
});
