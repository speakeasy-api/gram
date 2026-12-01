// @vitest-environment node
import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import { describe, expect, it } from "vitest";
import { startOfClientId, startingSignInRows } from "./startingSignInRow";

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
