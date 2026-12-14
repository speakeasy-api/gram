import {
  GatewayInstructionsSection,
  GatewaySettingsTab,
} from "./GatewaySettingsTab";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { MemoryRouter } from "react-router";
import { unrecognized } from "@gram/client/types/unrecognized.js";
import type { MetaMcpServer } from "@gram/client/models/components/metamcpserver.js";
import { NetworkAccessSection } from "@/pages/mcp/x/tabs/settings/sections/NetworkAccessSection";
import { ServerUrlSection } from "@/pages/mcp/x/tabs/settings/sections/ServerUrlSection";
import directInstructions from "./builtin-gateway-direct-instructions.txt?raw";
import builtInInstructions from "./builtin-gateway-instructions.txt?raw";

const state = vi.hoisted(() => ({
  canWriteMCPServer: vi.fn(),
  requireScope: vi.fn(),
  mutate: vi.fn(),
  isPending: false,
  onSuccess: undefined as undefined | (() => Promise<void>),
  invalidateQueries: vi.fn().mockResolvedValue(undefined),
  invalidateGet: vi.fn().mockResolvedValue(undefined),
  invalidateList: vi.fn().mockResolvedValue(undefined),
}));
vi.mock("@/hooks/useToolsetUrl", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/hooks/useToolsetUrl")>()),
  useResolvedMcpServerUrl: () => ({
    mcpUrl: undefined,
    installPageUrl: undefined,
    loading: false,
  }),
}));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    canWriteMCPServer: state.canWriteMCPServer,
  }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: (props: {
    children: React.ReactNode;
    resourceId?: string;
    scope: string;
  }) => {
    state.requireScope(props);
    return props.children;
  },
}));
vi.mock("./GatewayDiscoverySection", () => ({
  GatewayDiscoverySection: () => null,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock(
  "@/pages/mcp/x/tabs/settings/sections/authentication/AuthenticationSection",
  () => ({ AuthenticationSectionBody: vi.fn() }),
);
vi.mock(
  "@/pages/mcp/x/tabs/settings/sections/authentication/authTarget",
  () => ({ useMetaMcpAuthTarget: vi.fn() }),
);
vi.mock("@/pages/mcp/x/tabs/settings/sections/ServerUrlSection", () => ({
  MCP_SERVER_URL_SECTION_ID: "server-url",
  ServerUrlSection: vi.fn(),
}));
vi.mock("@/pages/mcp/x/tabs/settings/sections/NetworkAccessSection", () => ({
  NetworkAccessSection: vi.fn(),
}));
vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({ invalidateQueries: state.invalidateQueries }),
}));
vi.mock("@gram/client/react-query/deleteMetaMcpServer.js", () => ({
  useDeleteMetaMcpServerMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));
vi.mock("@gram/client/react-query/updateMetaMcpServer.js", () => ({
  useUpdateMetaMcpServerMutation: ({
    onSuccess,
  }: {
    onSuccess: () => Promise<void>;
  }) => {
    state.onSuccess = onSuccess;
    return { mutate: state.mutate, isPending: state.isPending, isError: false };
  },
}));
vi.mock("@gram/client/react-query/getMetaMcpServer.js", () => ({
  invalidateAllGetMetaMcpServer: state.invalidateGet,
}));
vi.mock("@gram/client/react-query/metaMcpServers.js", () => ({
  invalidateAllMetaMcpServers: state.invalidateList,
}));

const server = {
  id: "gateway-test",
  projectId: "project-test",
  name: "Gateway",
  instructions: "Original",
  discoveryMode: "progressive",
} as MetaMcpServer;
const renderSection = (instructions = server.instructions) =>
  render(
    <GatewayInstructionsSection metaMcpServer={{ ...server, instructions }} />,
  );
const textarea = () =>
  screen.getByLabelText("Custom instructions") as HTMLTextAreaElement;
const save = () =>
  screen.getByRole("button", { name: /sav/i }) as HTMLButtonElement;

afterEach(cleanup);
beforeEach(() => {
  vi.clearAllMocks();
  state.canWriteMCPServer.mockReturnValue(true);
  state.isPending = false;
});

describe("Gateway network access", () => {
  it("passes the gateway and its loaded endpoints to the shared control", () => {
    render(
      <MemoryRouter>
        <GatewaySettingsTab
          metaMcpServer={server}
          endpoints={[]}
          isLoadingEndpoints={false}
        />
      </MemoryRouter>,
    );
    expect(NetworkAccessSection).toHaveBeenCalledTimes(1);
    expect(vi.mocked(NetworkAccessSection).mock.calls[0]?.[0]).toEqual({
      metaMcpServer: server,
      endpoints: [],
      endpointsStatus: "ready",
    });
  });

  it("tells the shared control when the endpoints failed to load", () => {
    render(
      <MemoryRouter>
        <GatewaySettingsTab
          metaMcpServer={server}
          endpoints={[]}
          isLoadingEndpoints={false}
          endpointsFailed
        />
      </MemoryRouter>,
    );
    expect(
      vi.mocked(NetworkAccessSection).mock.calls[0]?.[0].endpointsStatus,
    ).toBe("error");
    // Gateway URL says so too, instead of showing an empty address list.
    expect(vi.mocked(ServerUrlSection).mock.calls[0]?.[0].endpointsFailed).toBe(
      true,
    );
  });

  it("does not offer private access while endpoints are loading", () => {
    render(
      <MemoryRouter>
        <GatewaySettingsTab
          metaMcpServer={server}
          endpoints={[]}
          isLoadingEndpoints={true}
        />
      </MemoryRouter>,
    );
    // Still rendered, so Public only stays available, but told the
    // addresses are loading so it offers no private mode.
    expect(
      vi.mocked(NetworkAccessSection).mock.calls[0]?.[0].endpointsStatus,
    ).toBe("loading");
  });
});

describe("Gateway instructions", () => {
  it("checks both edit and save permissions against the gateway", () => {
    state.canWriteMCPServer.mockReturnValue(false);
    renderSection();
    expect(state.canWriteMCPServer).toHaveBeenCalledWith({
      serverId: server.id,
      projectId: server.projectId,
    });
    expect(state.requireScope).toHaveBeenCalledWith(
      expect.objectContaining({
        scope: "mcp:write",
        resourceId: server.id,
        projectId: server.projectId,
      }),
    );
    expect(textarea().disabled).toBe(true);
    fireEvent.change(textarea(), { target: { value: "Changed" } });
    expect(save().disabled).toBe(true);
  });

  it("counts Unicode code points like the server at the length boundary", () => {
    renderSection();
    fireEvent.change(textarea(), {
      target: { value: `  ${"😀".repeat(10000)}  ` },
    });
    expect(screen.getByText("10,000 / 10,000 characters.")).toBeTruthy();
    expect(save().disabled).toBe(false);
    fireEvent.click(save());
    expect(state.mutate).toHaveBeenCalledWith(
      expect.objectContaining({
        request: expect.objectContaining({
          updateMetaMcpServerForm: expect.objectContaining({
            instructions: "😀".repeat(10000),
          }),
        }),
      }),
    );
    fireEvent.change(textarea(), { target: { value: "😀".repeat(10001) } });
    expect(save().disabled).toBe(true);
    expect(
      screen.getByText("Instructions must be 10,000 characters or fewer."),
    ).toBeTruthy();
  });

  it("sends an empty string to restore defaults without resubmitting the issuer", () => {
    render(
      <GatewayInstructionsSection
        metaMcpServer={{ ...server, userSessionIssuerId: "existing-issuer" }}
      />,
    );
    fireEvent.change(textarea(), { target: { value: " \n " } });
    fireEvent.click(save());
    expect(state.mutate).toHaveBeenCalledWith({
      request: {
        updateMetaMcpServerForm: {
          id: server.id,
          name: server.name,
          instructions: "",
        },
      },
    });
  });

  it.each([undefined, "", "Original"])(
    "edits instructions without changing discovery mode (saved: %s)",
    (instructions) => {
      render(
        <GatewayInstructionsSection
          metaMcpServer={{ ...server, instructions }}
        />,
      );
      const initial = instructions || builtInInstructions;
      expect(textarea().value).toBe(initial);
      expect(save().disabled).toBe(true);
      expect(screen.queryByRole("radiogroup")).toBeNull();
      expect(screen.queryByRole("radio")).toBeNull();
      const edited = `${initial.trim()}\nUse the approved workflow.`;
      fireEvent.change(textarea(), { target: { value: edited } });
      expect(save().disabled).toBe(false);
      fireEvent.click(save());
      expect(state.mutate).toHaveBeenCalledWith({
        request: {
          updateMetaMcpServerForm: {
            id: server.id,
            name: server.name,
            instructions: edited,
          },
        },
      });
    },
  );

  it.each([undefined, "", "Original"])(
    "restores the actual default after clearing and refetching (saved: %s)",
    async (instructions) => {
      const view = render(
        <GatewayInstructionsSection
          metaMcpServer={{ ...server, instructions }}
        />,
      );
      fireEvent.change(textarea(), { target: { value: " \n " } });
      expect(save().disabled).toBe(false);
      fireEvent.click(save());
      expect(
        state.mutate.mock.calls[0]![0].request.updateMetaMcpServerForm
          .instructions,
      ).toBe("");
      await act(async () => {
        await state.onSuccess!();
      });
      view.rerender(
        <GatewayInstructionsSection
          metaMcpServer={{ ...server, instructions: undefined }}
        />,
      );
      expect(textarea().value).toBe(builtInInstructions);
      expect(save().disabled).toBe(true);
    },
  );

  it.each(["\0", " \0\n "])(
    "restores the actual default for a normalized-empty draft %j when already unset",
    async (draft) => {
      const view = render(
        <GatewayInstructionsSection
          metaMcpServer={{ ...server, instructions: undefined }}
        />,
      );
      fireEvent.change(textarea(), { target: { value: draft } });
      expect(save().disabled).toBe(false);
      fireEvent.click(save());
      expect(state.mutate).toHaveBeenCalledTimes(1);
      await act(async () => {
        await state.onSuccess!();
      });
      view.rerender(
        <GatewayInstructionsSection
          metaMcpServer={{ ...server, instructions: undefined }}
        />,
      );
      expect(textarea().value).toBe(builtInInstructions);
      expect(save().disabled).toBe(true);
    },
  );

  describe("copy default instructions", () => {
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    const stubClipboard = (writeText: (text: string) => Promise<void>) => {
      Object.defineProperty(navigator, "clipboard", {
        value: { writeText },
        configurable: true,
      });
    };
    afterEach(() => {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else Reflect.deleteProperty(navigator, "clipboard");
    });

    it("copies the built-in text and confirms", async () => {
      const writeText = vi.fn().mockResolvedValue(undefined);
      stubClipboard(writeText);
      renderSection();
      fireEvent.click(
        screen.getByRole("button", { name: /Copy default instructions/i }),
      );
      expect(writeText).toHaveBeenCalledTimes(1);
      expect(writeText.mock.calls[0]![0]).toContain("Work from the outside in");
      expect(
        await screen.findByRole("button", { name: /Copied/i }),
      ).toBeTruthy();
    });

    it("does not claim success when the clipboard write fails", async () => {
      stubClipboard(vi.fn().mockRejectedValue(new Error("denied")));
      renderSection();
      fireEvent.click(
        screen.getByRole("button", { name: /Copy default instructions/i }),
      );
      await new Promise((resolve) => {
        setTimeout(resolve, 0);
      });
      expect(screen.queryByRole("button", { name: /Copied/i })).toBeNull();
      expect(
        screen.getByRole("button", { name: /Copy default instructions/i }),
      ).toBeTruthy();
    });
  });

  it("does not permit edits that would be overwritten by an in-flight save", () => {
    state.isPending = true;
    renderSection();
    expect(textarea().disabled).toBe(true);
    expect(save().disabled).toBe(true);
  });

  it("invalidates live inspection after saving so the next connection shows new instructions", async () => {
    renderSection();
    await state.onSuccess!();
    expect(state.invalidateGet).toHaveBeenCalled();
    expect(state.invalidateList).toHaveBeenCalled();
    expect(state.invalidateQueries).toHaveBeenCalledWith({
      queryKey: ["gatewayInspection"],
    });
  });

  it("starts pristine with defaults and resets the draft when navigating gateways", () => {
    const view = render(
      <GatewayInstructionsSection
        metaMcpServer={{ ...server, instructions: undefined }}
      />,
    );
    expect(textarea().value).toBe(builtInInstructions);
    expect(save().disabled).toBe(true);
    fireEvent.change(textarea(), { target: { value: "Unsaved" } });
    view.rerender(
      <GatewayInstructionsSection
        metaMcpServer={{
          ...server,
          id: "other-gateway",
          instructions: "Other",
        }}
      />,
    );
    expect(textarea().value).toBe("Other");
    expect(save().disabled).toBe(true);
  });
});

it.each(["future_mode", "constructor", "__proto__"])(
  "does not infer instructions for %s",
  (mode) => {
    render(
      <GatewayInstructionsSection
        metaMcpServer={{
          ...server,
          discoveryMode: unrecognized(mode),
          instructions: undefined,
        }}
      />,
    );
    expect(textarea().value).toBe("");
    expect(textarea().disabled).toBe(true);
    expect(textarea().placeholder).toBe("Default instructions unavailable");
    expect(screen.queryByText(/\/ 10,000 characters\./)).toBeNull();
    expect(
      screen.queryByRole("button", { name: /Copy default instructions/i }),
    ).toBeNull();
    expect(
      screen.getByText(
        /Refresh the page to view or restore default instructions/,
      ),
    ).toBeTruthy();
    fireEvent.change(textarea(), {
      target: { value: "Cannot save inferred instructions" },
    });
    fireEvent.click(save());
    expect(save().disabled).toBe(true);
    expect(state.mutate).not.toHaveBeenCalled();
  },
);

it("preserves explicit custom instructions for an unknown mode without inferring a reset", () => {
  render(
    <GatewayInstructionsSection
      metaMcpServer={{ ...server, discoveryMode: unrecognized("future_mode") }}
    />,
  );
  expect(textarea().value).toBe("Original");
  expect(textarea().disabled).toBe(false);
  expect(screen.getByText("8 / 10,000 characters.")).toBeTruthy();
  expect(
    screen.getByText(
      /Refresh the page to view or restore default instructions/,
    ),
  ).toBeTruthy();
  fireEvent.change(textarea(), {
    target: { value: "Updated custom instructions" },
  });
  expect(screen.getByText("27 / 10,000 characters.")).toBeTruthy();
  fireEvent.click(save());
  expect(state.mutate).toHaveBeenCalledWith({
    request: {
      updateMetaMcpServerForm: {
        id: server.id,
        name: server.name,
        userSessionIssuerId: undefined,
        instructions: "Updated custom instructions",
      },
    },
  });
  state.mutate.mockClear();
  for (const value of ["", " \0 ", "\0 \0"]) {
    fireEvent.change(textarea(), { target: { value } });
    expect(save().disabled).toBe(true);
    fireEvent.click(save());
    expect(state.mutate).not.toHaveBeenCalled();
  }
});

it("uses the direct default instructions for direct discovery", () => {
  render(
    <GatewayInstructionsSection
      metaMcpServer={{
        ...server,
        discoveryMode: "direct",
        instructions: undefined,
      }}
    />,
  );
  expect(textarea().value).toBe(directInstructions.trimEnd());
  expect(save().disabled).toBe(true);
});

it("discards an inferred draft after the current mode becomes unknown", () => {
  const { rerender } = renderSection("");
  fireEvent.change(textarea(), {
    target: { value: "Draft built from progressive instructions" },
  });
  rerender(
    <GatewayInstructionsSection
      metaMcpServer={{
        ...server,
        discoveryMode: unrecognized("future_mode"),
        instructions: undefined,
      }}
    />,
  );
  expect(textarea().value).toBe("");
  expect(textarea().disabled).toBe(true);
  expect(save().disabled).toBe(true);
  fireEvent.click(save());
  expect(state.mutate).not.toHaveBeenCalled();
});

it("uses Python instructions when editing an available Code gateway", () => {
  render(
    <GatewayInstructionsSection
      metaMcpServer={{
        ...server,
        instructions: undefined,
        discoveryMode: "code_mode",
        codeModeEnabled: true,
      }}
    />,
  );
  expect(textarea().value).toContain("one execute tool for Python");
  expect(textarea().value).not.toContain("list_servers");
});

it("uses Progressive instructions while a saved Code gateway runtime is off", () => {
  render(
    <GatewayInstructionsSection
      metaMcpServer={{
        ...server,
        instructions: undefined,
        discoveryMode: "code_mode",
        codeModeEnabled: false,
      }}
    />,
  );
  expect(textarea().value).toContain("list_servers");
  expect(textarea().value).not.toContain("one execute tool for Python");
});
