import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { GeneralSection } from "./GeneralSection";

const state = vi.hoisted(() => ({
  grants: [] as Array<{
    scope: string;
    selectors: Array<Record<string, string>>;
  }>,
  save: vi.fn(),
  unsavedChanges: vi.fn(),
}));

vi.mock("@/hooks/useRBAC", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/hooks/useRBAC")>();
  return {
    ...actual,
    useRBAC: () => ({
      hasScope: (
        ...args: Parameters<ReturnType<typeof actual.useRBAC>["hasScope"]>
      ) => actual.hasScopeInGrants(state.grants, ...args),
    }),
  };
});
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}));
vi.mock("@/components/detail/settings-layout", async (importOriginal) => ({
  ...(await importOriginal<
    typeof import("@/components/detail/settings-layout")
  >()),
  useReportUnsavedChanges: state.unsavedChanges,
}));
vi.mock("@/pages/mcp/x/useFollowRenamedServer", () => ({
  useFollowRenamedServer: () => vi.fn(),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/updateMcpServer.js", () => ({
  useUpdateMcpServerMutation: () => ({ isPending: false, isError: false }),
}));
vi.mock("@gram/client/react-query/getMcpMetadata.js", () => ({
  useGetMcpMetadata: () => ({ data: { metadata: {} } }),
}));
vi.mock("@/components/mcp_install_page/useMcpMetadataForm", () => ({
  useMcpMetadataMetadataForm: () => ({
    brandingDirty: true,
    isLoading: false,
    saveAsync: state.save,
    logoUploadHandlers: {
      renderFilePreview: () => <img alt="Server icon" src="/icon.png" />,
      onUpload: vi.fn(),
    },
  }),
}));

const server = {
  id: "server-a",
  projectId: "project-a",
  name: "Example server",
  visibility: "private",
} as McpServer;

function allow(resourceId: string, projectId = "project-a") {
  state.grants = [
    {
      scope: "mcp:write",
      selectors: [{ resourceKind: "mcp", resourceId, projectId }],
    },
  ];
}

function expectReadOnly() {
  expect(screen.getByRole("img", { name: "Server icon" })).toBeTruthy();
  expect(
    (screen.getByLabelText("Display name") as HTMLInputElement).disabled,
  ).toBe(true);
  expect(
    (screen.getByRole("button", { name: "Change icon" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  const save = screen.getByRole("button", { name: "Save" });
  expect((save as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(save);
  expect(state.save).not.toHaveBeenCalled();
  expect(state.unsavedChanges).toHaveBeenLastCalledWith(false);
}

beforeEach(() => {
  state.grants = [];
  state.save.mockReset();
  state.unsavedChanges.mockReset();
});
afterEach(cleanup);

describe("GeneralSection write access", () => {
  it("keeps branding read-only when write access is for another server", () => {
    allow("server-b");
    render(<GeneralSection mcpServer={server} />);
    expectReadOnly();
  });

  it("keeps branding read-only for a wildcard in another project", () => {
    allow("*", "project-b");
    render(<GeneralSection mcpServer={server} />);
    expectReadOnly();
  });

  it.each(["server-a", "*"])(
    "allows branding edits for %s in this project",
    (resourceId) => {
      allow(resourceId);
      render(<GeneralSection mcpServer={server} />);
      expect(
        (screen.getByLabelText("Display name") as HTMLInputElement).disabled,
      ).toBe(false);
      expect(
        (
          screen.getByRole("button", {
            name: "Change icon",
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(false);
      fireEvent.click(screen.getByRole("button", { name: "Save" }));
      expect(state.save).toHaveBeenCalledOnce();
      expect(state.unsavedChanges).toHaveBeenLastCalledWith(true);
    },
  );

  it("uses the toolset grant for a toolset-backed server", () => {
    allow("toolset-a");
    render(
      <GeneralSection mcpServer={{ ...server, toolsetId: "toolset-a" }} />,
    );
    expect(
      (screen.getByRole("button", { name: "Save" }) as HTMLButtonElement)
        .disabled,
    ).toBe(false);
  });

  it("does not substitute a server ID grant for its toolset grant", () => {
    allow("server-a");
    render(
      <GeneralSection mcpServer={{ ...server, toolsetId: "toolset-a" }} />,
    );
    expectReadOnly();
  });
});
