// @vitest-environment node
import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { RemoteMcpServerHeader } from "@gram/client/models/components/remotemcpserverheader.js";
import { describe, expect, it } from "vitest";
import {
  credentialsSettingHeader,
  customHeaderDraft,
  customHeaderFields,
  customHeadersProblem,
  matchesSaved,
  newCustomHeaderDraft,
  renameOrder,
} from "./customHeaders";

function header(
  overrides: Partial<RemoteMcpServerHeader> = {},
): RemoteMcpServerHeader {
  return {
    id: "header-1",
    name: "X-Tenant",
    value: "acme",
    isRequired: false,
    isSecret: false,
    createdAt: new Date(0),
    updatedAt: new Date(0),
    ...overrides,
  };
}

describe("custom header drafts", () => {
  it("keeps the saved description", () => {
    const draft = customHeaderDraft(
      header({ description: "Tenant routing", isRequired: true }),
    );
    expect(customHeaderFields({ ...draft, value: "globex" })).toEqual({
      name: "X-Tenant",
      description: "Tenant routing",
      isRequired: true,
      isSecret: false,
      value: "globex",
    });
  });

  it("never sends the redacted placeholder as a secret's value", () => {
    const saved = header({ isSecret: true, value: "***" });
    const draft = customHeaderDraft(saved);
    expect(draft.value).toBe("");
    expect(matchesSaved(draft, saved)).toBe(true);
    expect(customHeadersProblem([draft])).toBeNull();
    expect(customHeaderFields(draft)).toMatchObject({
      isSecret: true,
      value: undefined,
    });
  });

  it("saves a header copied from the caller as its source", () => {
    const draft = customHeaderDraft(
      header({ value: undefined, valueFromRequestHeader: "X-Token" }),
    );
    expect(
      customHeaderFields({ ...draft, fromHeader: " X-Other " }),
    ).toMatchObject({ isSecret: false, valueFromRequestHeader: "X-Other" });
    expect(customHeadersProblem([{ ...draft, fromHeader: "Cookie" }])).toMatch(
      /never forwarded/,
    );
  });

  it.each([
    ["", "acme", "Every header needs a name."],
    [
      "X Region",
      "eu",
      "“X Region” can't be a header name. Leave out spaces and separators such as “:”.",
    ],
    ["X-Region", " ", "Enter a value for “X-Region”."],
    ["x_tenant", "acme", "“x_tenant” is listed twice."],
    ["Authorization", "Bearer token", null],
    [
      "Mcp-Method",
      "tools/list",
      "“Mcp-Method” is reserved and cannot be sent to the server.",
    ],
    ["X-Region", "eu", null],
  ])("checks a new header named %j with value %j", (name, value, problem) => {
    expect(
      customHeadersProblem(
        [
          customHeaderDraft(header()),
          { ...newCustomHeaderDraft(), name, value },
        ],
        [header()],
      ),
    ).toBe(problem);
  });

  it("asks for a secret's value again before storing it as plain text", () => {
    const secret = customHeaderDraft(header({ isSecret: true, value: "***" }));
    const plain = { ...secret, isSecret: false };
    expect(customHeadersProblem([plain])).toMatch(/again to store it as plain/);
    const entered = { ...plain, value: "acme" };
    expect(customHeadersProblem([entered])).toBeNull();
    expect(customHeaderFields(entered)).toMatchObject({
      isSecret: false,
      value: "acme",
    });
  });

  it("needs a stored value once a header stops copying the caller's", () => {
    const saved = header({ value: undefined, valueFromRequestHeader: "X-In" });
    const draft = customHeaderDraft(saved);
    expect(matchesSaved(draft, saved)).toBe(true);
    const stored = { ...draft, source: "stored" as const };
    expect(customHeadersProblem([stored])).toMatch(/Enter a value/);
    expect(customHeaderFields({ ...stored, value: "acme" })).toEqual({
      name: "X-Tenant",
      description: undefined,
      isRequired: false,
      isSecret: true,
      value: "acme",
    });
  });

  it("checks a caller header's name before saving", () => {
    const draft = customHeaderDraft(
      header({ value: undefined, valueFromRequestHeader: "X-In" }),
    );
    expect(customHeadersProblem([{ ...draft, fromHeader: "X Bad" }])).toMatch(
      /can't be a header name/,
    );
  });

  it("lets older colliding names stay, but not a new collision", () => {
    const saved = [
      header({ id: "a", name: "X-Foo" }),
      header({ id: "b", name: "x_foo" }),
      header({ id: "c", name: "X-Tenant" }),
    ];
    const [a, b, c] = saved.map(customHeaderDraft);
    const edited = { ...a!, value: "new" };
    expect(customHeadersProblem([edited, b!, c!], saved)).toBeNull();
    const renamed = { ...c!, name: "X-Foo" };
    expect(customHeadersProblem([a!, b!, renamed], saved)).toMatch(
      /listed twice/,
    );
  });

  it("renames a header only once its new name is free", () => {
    const saved = [
      header({ id: "a", name: "X-A" }),
      header({ id: "b", name: "X-B" }),
    ];
    const [a, b] = saved.map(customHeaderDraft);
    const chain = [
      { ...a!, name: "X-B" },
      { ...b!, name: "X-C" },
    ];
    expect(renameOrder(chain, saved)?.map(({ id }) => id)).toEqual(["b", "a"]);
    const swap = [
      { ...a!, name: "X-B" },
      { ...b!, name: "X-A" },
    ];
    expect(customHeadersProblem(swap, saved)).toMatch(/trade names/);
    // Removing the header that holds the name frees it.
    expect(customHeadersProblem([chain[0]!], saved)).toBeNull();
  });

  it("counts Required and Secret as changes", () => {
    const draft = customHeaderDraft(header());
    expect(matchesSaved({ ...draft, isRequired: true }, header())).toBe(false);
    expect(matchesSaved({ ...draft, isSecret: true }, header())).toBe(false);
  });
});

describe("credentialsSettingHeader", () => {
  const credential = (fields: Partial<AuthClient>): AuthClient =>
    ({
      name: "Key",
      enabled: true,
      clientType: "static_credential",
      authClientSource: "admin",
      headers: [{ name: "X-Tenant" }],
      ...fields,
    }) as AuthClient;

  it.each<[string, string, Partial<AuthClient>, string[]]>([
    ["the same name", "X-Tenant", {}, ["Key"]],
    ["another case and separator", "x_tenant", {}, ["Key"]],
    ["another name", "X-Region", {}, []],
    ["no name yet", " ", {}, []],
    ["a credential that is off", "X-Tenant", { enabled: false }, []],
    [
      "a copy of the server's own header",
      "X-Tenant",
      { authClientSource: "backfill" },
      [],
    ],
    [
      "Authorization from sign-in",
      "authorization",
      { clientType: "remote_session", headers: [] },
      ["Key"],
    ],
    [
      "sign-in through a credential created from the server's headers",
      "Authorization",
      {
        clientType: "remote_session",
        authClientSource: "backfill",
        headers: [],
      },
      ["Key"],
    ],
    ["Authorization beside an API key", "Authorization", {}, []],
  ])("matches %s", (_case, name, fields, expected) => {
    expect(credentialsSettingHeader(name, [credential(fields)])).toEqual(
      expected,
    );
  });
});
