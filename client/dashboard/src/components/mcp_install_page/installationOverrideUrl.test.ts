import { describe, expect, it } from "vitest";
import {
  installationOverrideUrlError,
  withoutInvalidInstallationOverrideUrl,
} from "./installationOverrideUrl";

describe("installationOverrideUrlError", () => {
  it.each([
    undefined,
    "",
    "https://install.example.com",
    "https://install.example.com/setup?ref=docs#top",
    "https://install.example.com:8443/setup%20guide",
    "HTTPS://Install.Example.com/path@segment",
  ])("accepts %s", (value) => {
    expect(installationOverrideUrlError(value)).toBeUndefined();
  });

  it.each([
    "http://install.example.com",
    "vscode://example.extension/install",
    "javascript:alert(1)",
    "data:text/html,hello",
    "//install.example.com",
    "/install",
    "https:///install",
    "https:install.example.com",
    "https://user@install.example.com",
    "https://user:pass@install.example.com",
    "https://@install.example.com",
    "https://install.example.com\\@other.example.com/",
    " https://install.example.com",
    "https://install.example.com/%zz",
    "https://install.example.com/?q=%zz",
    "https://install.example.com/setup guide",
    "https://install.example.com/setup guide",
    "https://install.example.com:65536/setup",
    "https://bücher.example.com/",
    "https://install%2eexample.com/setup",
    "https://192.0.2.999/setup",
    "https://192.0.2.1/setup",
    "https://[install.example.com]/setup",
    "https://[2001:db8::1]/setup",
    "https://localhost/setup",
    "https://install..example.com/setup",
    "https://-install.example.com/setup",
  ])("rejects %s", (value) => {
    expect(installationOverrideUrlError(value)).toBeDefined();
  });
});

describe("withoutInvalidInstallationOverrideUrl", () => {
  it("clears an invalid stored override and keeps the other fields", () => {
    expect(
      withoutInvalidInstallationOverrideUrl({
        installationOverrideUrl: "https://install.example.com/%zz",
        instructions: "Updated instructions",
      }),
    ).toEqual({
      installationOverrideUrl: undefined,
      instructions: "Updated instructions",
    });
  });

  it("clears a stored override with an escaped host", () => {
    expect(
      withoutInvalidInstallationOverrideUrl({
        installationOverrideUrl: "https://install%2eexample.com/setup",
        instructions: "Updated instructions",
      }),
    ).toEqual({
      installationOverrideUrl: undefined,
      instructions: "Updated instructions",
    });
  });

  it("keeps a valid override", () => {
    const params = {
      installationOverrideUrl: "https://install.example.com/setup",
      instructions: "Updated instructions",
    };
    expect(withoutInvalidInstallationOverrideUrl(params)).toBe(params);
  });
});
