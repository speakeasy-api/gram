// @vitest-environment node
import { expect, it } from "vitest";
import { parseRedirectHost, redirectImpact } from "./redirectHosts";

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
