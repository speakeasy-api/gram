import { describe, expect, it } from "vitest";
import { hasScopeInGrants } from "@/hooks/useRBAC";
import { canViewConnectionActivity } from "./access";

type Grant = Parameters<typeof hasScopeInGrants>[0][number];

const viewer =
  (grants: Grant[]) =>
  (scope: string, resourceId?: string, projectId?: string) =>
    hasScopeInGrants(grants, scope as never, resourceId, projectId);

const grant = (scope: string, selector?: Record<string, string>): Grant =>
  ({
    scope,
    selectors: selector ? [selector] : undefined,
  }) as unknown as Grant;

describe("canViewConnectionActivity", () => {
  it("accepts Manage MCP servers on every server of the project", () => {
    const grants = [
      grant("mcp:write", {
        resourceKind: "mcp",
        resourceId: "*",
        projectId: "p1",
      }),
    ];
    expect(canViewConnectionActivity(viewer(grants), "p1")).toBe(true);
    expect(canViewConnectionActivity(viewer(grants), "p2")).toBe(false);
  });

  it("does not accept Manage MCP servers on one server only", () => {
    const grants = [
      grant("mcp:write", {
        resourceKind: "mcp",
        resourceId: "server-1",
        projectId: "p1",
      }),
    ];
    expect(canViewConnectionActivity(viewer(grants), "p1")).toBe(false);
  });

  it("accepts View tool logs on the project", () => {
    const grants = [
      grant("log:read", { resourceKind: "project", resourceId: "p1" }),
    ];
    expect(canViewConnectionActivity(viewer(grants), "p1")).toBe(true);
    expect(canViewConnectionActivity(viewer(grants), "p2")).toBe(false);
  });

  it("refuses View MCP servers and no project", () => {
    expect(canViewConnectionActivity(viewer([grant("mcp:read")]), "p1")).toBe(
      false,
    );
    expect(canViewConnectionActivity(viewer([grant("mcp:write")]), "")).toBe(
      false,
    );
  });
});
