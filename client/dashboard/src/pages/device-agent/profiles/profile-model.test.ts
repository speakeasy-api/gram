// @vitest-environment node
import type { DeviceProfile } from "@gram/client/models/components/deviceprofile.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { describe, expect, it } from "vitest";
import {
  type AudienceLookups,
  describeAudience,
  draftConfigurations,
  dropTarget,
  draftFromProfile,
  emailPrincipal,
  isCatchAll,
  isVersionConflict,
  moveItem,
  sortProfiles,
  summarizeProfile,
  withNewRule,
} from "./profile-model";

const lookups = {
  roles: [{ name: "Dev", principalUrn: "role:organization:r1" }],
  members: [{ email: "ana@example.com", principalUrn: "user:u1" }],
  groups: [{ id: "g1", name: "Data Platform", memberCount: 3 }],
} as unknown as AudienceLookups;

function profile(overrides: Partial<DeviceProfile>): DeviceProfile {
  return {
    id: "p",
    name: "Profile",
    layer: "user",
    harnesses: ["claude_code"],
    configurations: [],
    ruleCount: 0,
    createdAt: new Date(0),
    updatedAt: new Date(0),
    version: "v1",
    ...overrides,
  };
}

describe("describeAudience", () => {
  it("names each audience kind", () => {
    expect(describeAudience("*", lookups)).toBe("Everyone");
    expect(describeAudience("email:sam@example.com", lookups)).toBe(
      "Person · sam@example.com",
    );
    expect(describeAudience("user:u1", lookups)).toBe(
      "Person · ana@example.com",
    );
    expect(describeAudience("role:organization:r1", lookups)).toBe(
      "Role · Dev",
    );
    expect(describeAudience("directory_group:g1", lookups)).toBe(
      "Group · Data Platform",
    );
  });

  it("never shows an id for a missing role, member or group", () => {
    expect(describeAudience("role:organization:gone", lookups)).toBe(
      "Role · Removed role",
    );
    expect(describeAudience("user:gone", lookups)).toBe(
      "Person · Former member",
    );
    expect(describeAudience("directory_group:gone", lookups)).toBe(
      "Group · Removed group",
    );
  });

  it("names All members as a broad audience, not a person", () => {
    expect(describeAudience("user:all", lookups)).toBe("All members");
  });

  it("does not call an audience removed while its list loads or failed", () => {
    const loading = {
      ...lookups,
      roles: [],
      members: [],
      groups: [],
      status: { roles: "pending", members: "pending", groups: "error" },
    } as AudienceLookups;
    expect(describeAudience("role:organization:r1", loading)).toBe(
      "Role · Loading…",
    );
    expect(describeAudience("user:u1", loading)).toBe("Person · Loading…");
    expect(describeAudience("directory_group:g1", loading)).toBe(
      "Group · Couldn't load name",
    );
  });

  it("decodes a directory attribute", () => {
    const key = btoa("department").replace(/=+$/, "");
    const value = btoa("Data").replace(/=+$/, "");
    expect(
      describeAudience(`directory_attribute:${key}:${value}`, lookups),
    ).toBe("Attribute · department = Data");
  });

  it("decodes a directory attribute's UTF-8 value", () => {
    const encode = (text: string) =>
      btoa(String.fromCharCode(...new TextEncoder().encode(text)))
        .replace(/\+/g, "-")
        .replace(/\//g, "_")
        .replace(/=+$/, "");
    expect(
      describeAudience(
        `directory_attribute:${encode("office")}:${encode("Montréal")}`,
        lookups,
      ),
    ).toBe("Attribute · office = Montréal");
  });
});

describe("rules", () => {
  it("adds a rule above a trailing Everyone rule", () => {
    const everyone = { principalUrn: "*", profileId: "default" };
    const person = {
      principalUrn: emailPrincipal(" Sam@Example.com "),
      profileId: "p",
    };
    expect(withNewRule([everyone], person)).toEqual([
      { principalUrn: "email:sam@example.com", profileId: "p" },
      everyone,
    ]);
    expect(withNewRule([person], everyone)).toEqual([person, everyone]);
  });

  it("treats All members as a catch-all too", () => {
    expect(isCatchAll("*")).toBe(true);
    expect(isCatchAll("user:all")).toBe(true);
    expect(isCatchAll("user:u1")).toBe(false);
    const allMembers = { principalUrn: "user:all", profileId: "default" };
    const person = { principalUrn: "user:u1", profileId: "p" };
    expect(withNewRule([allMembers], person)).toEqual([person, allMembers]);
    expect(withNewRule([person], allMembers)).toEqual([person, allMembers]);
  });

  it("moves a rule", () => {
    expect(moveItem(["a", "b", "c"], 2, 0)).toEqual(["c", "a", "b"]);
  });

  it("turns a drop line into the dragged rule's new index", () => {
    // Rule 3 dropped in the gap above rule 1.
    expect(dropTarget(2, 0)).toBe(0);
    // Rule 1 dropped below the last of three rules.
    expect(dropTarget(0, 3)).toBe(2);
    // The gaps right above and below the dragged rule leave it in place.
    expect(dropTarget(1, 1)).toBeNull();
    expect(dropTarget(1, 2)).toBeNull();
  });
});

describe("profiles", () => {
  it("lists Default first", () => {
    const sorted = sortProfiles([
      profile({ name: "Contractors" }),
      profile({ name: "Default" }),
      profile({ name: "Alpha" }),
    ]);
    expect(sorted.map((p) => p.name)).toEqual([
      "Default",
      "Alpha",
      "Contractors",
    ]);
  });

  it("summarizes layer, configurations and harnesses", () => {
    const rows = summarizeProfile(
      profile({
        layer: "managed",
        configurations: [
          {
            type: "inference_endpoint",
            body: {
              provider: "bedrock",
              region: "us-east-1",
              aws_profile: "speakeasy-bedrock",
              models: { main: "m", fast: "f" },
            },
          },
          { type: "hard_coded_config", body: { permissions: { deny: [] } } },
        ],
      }),
    );
    expect(rows.map((r) => `${r.label}: ${r.value}`)).toEqual([
      "Layer: Managed",
      "Provider: Amazon Bedrock",
      "Region: us-east-1",
      "AWS profile: speakeasy-bedrock",
      "Models: Main, Fast pinned",
      "Custom: permissions",
      "Harnesses: Claude Code",
    ]);
  });

  it("round-trips a profile through the editor draft", () => {
    const stored = profile({
      configurations: [
        {
          type: "inference_endpoint",
          body: {
            provider: "vertex",
            region: "us-east5",
            vertex_project_id: "acme-data",
          },
        },
        { type: "hard_coded_config", body: { env: { FOO: "1" } } },
      ],
    });
    const result = draftConfigurations(draftFromProfile(stored));
    expect(result).toEqual({ ok: true, configurations: stored.configurations });
  });

  it("drops fields the chosen provider does not use", () => {
    const draft = draftFromProfile(
      profile({
        configurations: [
          {
            type: "inference_endpoint",
            body: {
              provider: "bedrock",
              region: "us-east-1",
              aws_profile: "x",
            },
          },
        ],
      }),
    );
    draft.inference = {
      ...draft.inference!,
      provider: "gateway",
      baseURL: "https://gw.example.com",
    };
    expect(draftConfigurations(draft)).toEqual({
      ok: true,
      configurations: [
        {
          type: "inference_endpoint",
          body: { provider: "gateway", base_url: "https://gw.example.com" },
        },
      ],
    });
  });

  it("refuses custom config that is not a JSON object", () => {
    const draft = draftFromProfile(profile({}));
    draft.hardCoded = "[1]";
    expect(draftConfigurations(draft)).toEqual({
      ok: false,
      error: "Must be a JSON object",
    });
  });
});

describe("isVersionConflict", () => {
  const conflict = (message: string) =>
    new GramError(message, {
      response: new Response("{}", { status: 409 }),
      request: new Request("https://example.com"),
      body: "{}",
    });

  it("tells a stale version from other 409s", () => {
    expect(
      isVersionConflict(
        conflict(
          "the profile changed since it was read; read it again and retry",
        ),
      ),
    ).toBe(true);
    expect(
      isVersionConflict(conflict('a profile named "Vertex" already exists')),
    ).toBe(false);
    expect(isVersionConflict(new Error("changed since it was read"))).toBe(
      false,
    );
  });
});
