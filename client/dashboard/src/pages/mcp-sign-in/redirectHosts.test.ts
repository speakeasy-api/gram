// @vitest-environment node
import { expect, it } from "vitest";
import {
  clientNames,
  parseRedirectHost,
  redirectImpact,
  type RedirectClient,
} from "./redirectHosts";

it.each([
  [" HTTPS://Auth.Example.COM.:8443/oauth/return ", "auth.example.com", true],
  ["http://127.0.0.1:6229/return", "127.0.0.1", true],
  ["[0:0:0:0:0:0:0:1]", "::1", false],
  ["http://[::FFFF:127.0.0.1]:8443/return", "::ffff:127.0.0.1", true],
  ["LOCALHOST", "localhost", false],
])("normalizes exact host input %s", (raw, host, fromUrl) => {
  expect(parseRedirectHost(raw)).toEqual({ host, fromUrl });
});

it.each([
  "*.example.com",
  "127.1",
  "0x7f000001",
  "example.123",
  "example.com:8443",
  "example.com/callback",
  "com.example.app://oauth/return",
  "https://user:password@example.com/oauth/return",
  "https://[fe80::1%25eth0]/oauth/return",
  "https://bücher.example/oauth/return",
])("rejects unsupported host input %s", (raw) => {
  expect(parseRedirectHost(raw)).toHaveProperty("error");
});

it("counts a client with only unsupported redirects as fully blocked", () => {
  const unsupported = {
    id: "unsupported",
    name: "Unsupported client",
    source: "dcr",
    hosts: [],
    hasUnsupportedRedirect: true,
  };
  const partly = {
    ...unsupported,
    id: "partly",
    hosts: ["allowed.example.com"],
  };
  const impact = redirectImpact(
    [unsupported, partly],
    new Set(["allowed.example.com"]),
  );
  expect(impact.fullyBlocked).toBe(1);
  expect(impact.partiallyBlocked).toBe(1);
  expect(impact.blockedByHost.size).toBe(0);
  expect(impact.unsupportedClients.size).toBe(2);
});

const client = (
  id: string,
  name: string,
  usesAssistantCallback = false,
): RedirectClient => ({
  usesAssistantCallback,
  id,
  name,
  source: "dcr",
  hosts: [],
  hasUnsupportedRedirect: false,
});

it("lists each non-assistant client name once on shared hosts", () => {
  expect(
    clientNames([
      client("1", "Cursor"),
      client("2", "Claude Code"),
      client("3", "Cursor"),
      client("4", "Speakeasy Assistant: Support", true),
      client("5", "Speakeasy Assistant: Helpdesk"),
      client("6", "Coding Assistant"),
    ]),
  ).toBe(
    "Cursor, Claude Code, Speakeasy Assistant: Helpdesk, Coding Assistant",
  );
  expect(clientNames([])).toBe("");
});

it("labels assistant-only hosts without listing individual registrations", () => {
  expect(
    clientNames([
      client("1", "Speakeasy Assistant", true),
      client("2", "Speakeasy Assistant: Support", true),
      client("3", "Legacy registration", true),
    ]),
  ).toBe("Speakeasy assistants");
});
