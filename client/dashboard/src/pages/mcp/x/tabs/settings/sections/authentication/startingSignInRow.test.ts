// @vitest-environment node
import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import { describe, expect, it } from "vitest";
import {
  clientSettingsSummary,
  matchesEveryWord,
  scopeCountLabel,
  scopeListLayout,
  startOfClientId,
  startingSignInRows,
} from "./startingSignInRow";

const signIn = {
  id: "sign-in",
  clientId: "app.example.com",
} as RemoteSessionClient;

function credential(name: string, servers: [string, string][]): AuthClient {
  return {
    id: name,
    name,
    remoteSessionClientId: "sign-in",
    servers: servers.map(([id, projectId]) => ({
      id,
      name: id,
      projectId,
      public: false,
    })),
  } as AuthClient;
}

const rowFor = (credentials: AuthClient[]) =>
  startingSignInRows(
    [{ registration: signIn, label: "auth.example.com" }],
    credentials,
    "here",
  ).get("sign-in")!;

describe("startingSignInRows", () => {
  it("names two servers of this project and counts the rest", () => {
    const row = rowFor([
      credential("Accounts", [
        ["Calendar", "here"],
        ["Drive", "here"],
        ["Gmail", "here"],
        ["Sheets", "here"],
        ["Slides", "here"],
      ]),
    ]);
    expect(row.usedOn?.label).toBe("Used on Calendar, Drive and 3 more");
    expect(row.usedOn?.full).toBe("Calendar, Drive, Gmail, Sheets and Slides");
  });

  it("counts servers that share a name as separate servers", () => {
    expect(
      rowFor([
        credential("Accounts", [
          ["Calendar", "here"],
          ["Drive", "here"],
        ]),
        {
          ...credential("Copy", []),
          servers: [
            { id: "drive-2", name: "Drive", projectId: "here", public: false },
          ],
        } as AuthClient,
      ]).usedOn?.label,
    ).toBe("Used on Calendar, Drive and 1 more");
  });

  it("counts servers in other projects without naming them", () => {
    expect(
      rowFor([
        credential("Accounts", [
          ["Calendar", "here"],
          ["Remote one", "there"],
          ["Remote two", "there"],
        ]),
      ]).usedOn?.label,
    ).toBe("Used on Calendar and 2 servers in other projects");
    expect(
      rowFor([credential("Accounts", [["Remote one", "there"]])]).usedOn?.label,
    ).toBe("Used on 1 server in another project");
  });

  it("names a server once however many credentials use it", () => {
    expect(
      rowFor([
        credential("B", [["Calendar", "here"]]),
        credential("A", [["Calendar", "here"]]),
      ]).usedOn?.label,
    ).toBe("Used on Calendar");
  });

  it("titles by a credential in this project first, then by name", () => {
    expect(
      rowFor([
        credential("Alpha elsewhere", [["Remote", "there"]]),
        credential("Zulu here", [["Calendar", "here"]]),
        credential("Mike here", [["Drive", "here"]]),
      ]).title,
    ).toBe("Mike here");
  });

  it("says nothing about servers before the credentials load", () => {
    const row = startingSignInRows(
      [{ registration: signIn, label: "auth.example.com" }],
      undefined,
      "here",
    ).get("sign-in")!;
    expect(row.usedOn).toBeNull();
    expect(row.title).toBe("auth.example.com");
  });

  it("shows a hosted client by its short ID, not its document URL", () => {
    const row = startingSignInRows(
      [
        {
          registration: {
            id: "hosted-id",
            clientId: "https://app.example.com/oauth/client-metadata/hosted-id",
            clientIdMetadataUri:
              "https://app.example.com/oauth/client-metadata/hosted-id",
          } as RemoteSessionClient,
          label: "auth.example.com",
        },
      ],
      [],
      "here",
    ).get("hosted-id")!;
    expect(row.shortClientId).toBe("hosted-id");
    expect(row.clientId).toBe(
      "https://app.example.com/oauth/client-metadata/hosted-id",
    );
    expect(row.usedOn?.label).toBe("Not used on any server");
  });
});

describe("startOfClientId", () => {
  it("keeps the start, where two clients of one provider differ", () => {
    const a = startOfClientId(
      "481920375516-k2v9qc7m0aplnx4e8rjt5ws1dyb3hfgu.apps.googleusercontent.com",
    );
    const b = startOfClientId(
      "481920375516-p7d3xw0ztr6nqk1fsjm4ec9vay2lhbuo.apps.googleusercontent.com",
    );
    expect(a).toBe("481920375516-k2v9qc7m0ap…");
    expect(b).toBe("481920375516-p7d3xw0ztr6…");
    expect(a).not.toBe(b);
  });

  it("shows a short ID in full", () => {
    expect(startOfClientId("abc123")).toBe("abc123");
    expect(startOfClientId("x".repeat(24))).toBe("x".repeat(24));
  });
});

const base = "https://www.example-apis.com/auth/";
const urlScopes = (n: number) =>
  Array.from({ length: n }, (_, i) => `${base}product${i + 1}.readonly`);

describe("scopes on a row", () => {
  const rowWith = (scope: string[] | undefined) =>
    startingSignInRows(
      [{ registration: { ...signIn, scope }, label: "auth.example.com" }],
      [],
      "here",
    ).get("sign-in")!;

  it("keeps the stored order without repeats", () => {
    expect(rowWith(["openid", "repo", "openid"]).scopes).toEqual([
      "openid",
      "repo",
    ]);
    expect(rowWith(undefined).scopes).toEqual([]);
  });

  it("is found by any of its scopes", () => {
    const row = rowWith([`${base}calendar.events`]);
    expect(matchesEveryWord("", "calendar", row.keywords)).toBe(1);
    expect(matchesEveryWord("", "gmail", row.keywords)).toBe(0);
  });
});

describe("scopeCountLabel", () => {
  it("counts scopes, and says when none are set", () => {
    expect(scopeCountLabel(0)).toBe("No scopes set");
    expect(scopeCountLabel(1)).toBe("1 scope");
    expect(scopeCountLabel(23)).toBe("23 scopes");
  });
});

describe("scopeListLayout", () => {
  it("lists a few scopes whole, in one column", () => {
    expect(scopeListLayout(["read:user", "repo", "openid"])).toEqual({
      labels: ["read:user", "repo", "openid"],
      shown: ["read:user", "repo", "openid"],
      columns: 1,
      rows: 3,
      more: 0,
    });
    expect(scopeListLayout(["openid"]).columns).toBe(1);
  });

  it("drops a base that several scopes share", () => {
    const layout = scopeListLayout(["openid", ...urlScopes(3)]);
    expect(layout.shown).toEqual([
      "openid",
      "product1.readonly",
      "product2.readonly",
      "product3.readonly",
    ]);
  });

  it("splits a long list into columns of at most twelve", () => {
    const layout = scopeListLayout(urlScopes(23));
    expect(layout).toMatchObject({ columns: 2, rows: 12, more: 0 });
    expect(layout.shown).toHaveLength(23);
  });

  it("counts what does not fit in three columns", () => {
    const layout = scopeListLayout(urlScopes(60));
    expect(layout).toMatchObject({ columns: 3, rows: 11, more: 27 });
    expect(layout.shown[0]).toBe("product1.readonly");
    expect(layout.labels).toHaveLength(60);
  });

  it("fills three columns before counting the rest", () => {
    expect(scopeListLayout(urlScopes(36))).toMatchObject({
      columns: 3,
      rows: 12,
      more: 0,
    });
  });
});

describe("clientSettingsSummary", () => {
  const base = {
    from: "Calendar team",
    hosted: false,
    clientId: "481920375516-k2v9qc7m0aplnx4e8rjt5ws1dyb3hfgu.apps.example.test",
    secretEntered: false,
    sameRegistration: true,
    authMethod: "client_secret_post",
    audience: "",
  };

  it("names the copied client, its secret and how it is sent", () => {
    expect(clientSettingsSummary(base).text).toBe(
      "Copied from Calendar team: client ID 481920375516-k2v9qc7m0ap…, stored secret, secret in request body",
    );
  });

  it("adds the audience only when one is set", () => {
    expect(
      clientSettingsSummary({ ...base, audience: " https://api.example.com " })
        .text,
    ).toBe(
      "Copied from Calendar team: client ID 481920375516-k2v9qc7m0ap…, stored secret, secret in request body, audience https://api.example.com",
    );
  });

  it("says nothing more for the default method with the stored secret", () => {
    for (const authMethod of ["", "client_secret_basic"]) {
      expect(clientSettingsSummary({ ...base, authMethod }).text).toBe(
        "Copied from Calendar team: client ID 481920375516-k2v9qc7m0ap…, stored secret",
      );
    }
  });

  it("names the method in plain words", () => {
    expect(
      clientSettingsSummary({ ...base, authMethod: "none" }).text,
    ).toContain("481920375516-k2v9qc7m0ap…, no client secret");
    expect(
      clientSettingsSummary({ ...base, authMethod: "private_key_jwt" }).text,
    ).toContain("481920375516-k2v9qc7m0ap…, signed key");
    expect(
      clientSettingsSummary({
        ...base,
        authMethod: "client_secret_basic",
        sameRegistration: false,
      }).text,
    ).toContain(", no secret, secret in auth header");
  });

  it("follows edits", () => {
    expect(
      clientSettingsSummary({
        ...base,
        clientId: "other-app",
        secretEntered: true,
        sameRegistration: false,
        authMethod: "",
      }).text,
    ).toBe(
      "Copied from Calendar team: client ID other-app, new secret entered, secret in auth header",
    );
  });

  it("says a hosted client gets a new client ID", () => {
    expect(clientSettingsSummary({ ...base, hosted: true }).text).toBe(
      "Copied from Calendar team: new hosted client ID",
    );
  });
});
