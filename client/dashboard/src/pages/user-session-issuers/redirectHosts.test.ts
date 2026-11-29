// @vitest-environment node
import { expect, it } from "vitest";
import { parseRedirectHost } from "./redirectHosts";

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
