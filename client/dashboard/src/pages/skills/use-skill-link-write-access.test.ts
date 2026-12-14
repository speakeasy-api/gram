// @vitest-environment node
import { hasScopeInGrants } from "@/hooks/useRBAC";
import { describe, expect, it } from "vitest";
import { skillLinkWriteCheck } from "./use-skill-link-write-access";

const PROJECT = "project-a";

function allows(
  grants: Parameters<typeof hasScopeInGrants>[0],
  check: ReturnType<typeof skillLinkWriteCheck>,
): boolean {
  return hasScopeInGrants(
    grants,
    check.scope,
    check.resourceId,
    check.projectId,
  );
}

describe("skillLinkWriteCheck", () => {
  it("checks a gateway on its own id, as the server does", () => {
    expect(
      skillLinkWriteCheck(
        { kind: "meta_mcp_server", metaMcpServerId: "gateway-a" },
        PROJECT,
      ),
    ).toEqual({
      scope: "mcp:write",
      resourceId: "gateway-a",
      projectId: PROJECT,
    });
  });

  it("checks a server on its toolset grant id when given one", () => {
    expect(
      skillLinkWriteCheck(
        { kind: "mcp_server", mcpServerId: "server-a" },
        PROJECT,
        { grantResourceId: "toolset-a" },
      ),
    ).toEqual({
      scope: "mcp:write",
      resourceId: "toolset-a",
      projectId: PROJECT,
    });
  });

  it("checks the organization gateway on project write", () => {
    expect(
      skillLinkWriteCheck({ kind: "organization_gateway" }, PROJECT),
    ).toEqual({
      scope: "project:write",
      resourceId: PROJECT,
      projectId: PROJECT,
    });
  });

  it("lets Manage on one gateway add skills to that gateway only", () => {
    const grants = [
      {
        scope: "mcp:write",
        selectors: [{ resourceKind: "mcp", resourceId: "gateway-a" }],
      },
    ];
    const gatewayA = skillLinkWriteCheck(
      { kind: "meta_mcp_server", metaMcpServerId: "gateway-a" },
      PROJECT,
    );
    const gatewayB = skillLinkWriteCheck(
      { kind: "meta_mcp_server", metaMcpServerId: "gateway-b" },
      PROJECT,
    );
    expect(allows(grants, gatewayA)).toBe(true);
    expect(allows(grants, gatewayB)).toBe(false);
  });

  it("lets Manage on every server in the project add skills to any gateway", () => {
    const grants = [
      {
        scope: "mcp:write",
        selectors: [
          { resourceKind: "mcp", resourceId: "*", projectId: PROJECT },
        ],
      },
    ];
    const check = skillLinkWriteCheck(
      { kind: "meta_mcp_server", metaMcpServerId: "gateway-a" },
      PROJECT,
    );
    expect(allows(grants, check)).toBe(true);
  });
});
