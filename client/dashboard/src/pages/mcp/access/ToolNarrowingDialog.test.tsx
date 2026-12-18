import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ToolSelectionTool } from "@/components/tool-selection/ToolSelectionPanel";
import { ToolNarrowingDialog } from "./ToolNarrowingDialog";

afterEach(cleanup);

const catalog: ToolSelectionTool[] = [
  { name: "read_records", disposition: "unannotated" },
  { name: "search_records", disposition: "unannotated" },
];

describe("ToolNarrowingDialog", () => {
  it("toggles tool selection once by label and Space and saves tool names", async () => {
    const user = userEvent.setup();
    const onSave =
      vi.fn<ComponentProps<typeof ToolNarrowingDialog>["onSave"]>();
    render(
      <ToolNarrowingDialog
        serverId="server-a"
        serverName="Example server"
        catalog={catalog}
        tools={["read_records"]}
        dispositions={[]}
        pending={false}
        onSave={onSave}
        onClose={vi.fn<() => void>()}
      />,
    );
    const dialog = screen.getByRole("dialog");
    const checkbox = within(dialog).getByRole("checkbox", {
      name: "search_records",
    });
    const done = within(dialog).getByRole("button", { name: "Done" });
    expect(dialog.querySelector("button button")).toBeNull();
    expect(checkbox.getAttribute("aria-checked")).toBe("false");

    await user.click(within(dialog).getByText("search_records"));
    expect(checkbox.getAttribute("aria-checked")).toBe("true");
    expect(document.activeElement).toBe(checkbox);
    await user.click(done);
    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave).toHaveBeenLastCalledWith({
      tools: ["read_records", "search_records"],
      dispositions: [],
    });

    checkbox.focus();
    await user.keyboard(" ");
    expect(checkbox.getAttribute("aria-checked")).toBe("false");
    expect(document.activeElement).toBe(checkbox);
    await user.click(done);
    expect(onSave).toHaveBeenCalledTimes(2);
    expect(onSave).toHaveBeenLastCalledWith({
      tools: ["read_records"],
      dispositions: [],
    });
  });

  it("disables saving while pending", async () => {
    const user = userEvent.setup();
    const onSave =
      vi.fn<ComponentProps<typeof ToolNarrowingDialog>["onSave"]>();
    render(
      <ToolNarrowingDialog
        serverId="server-a"
        catalog={catalog}
        tools={["read_records"]}
        dispositions={[]}
        pending
        onSave={onSave}
        onClose={vi.fn<() => void>()}
      />,
    );
    const done = screen.getByRole("button", { name: "Done" });
    expect(done.hasAttribute("disabled")).toBe(true);
    await user.click(done);
    expect(onSave).not.toHaveBeenCalled();
  });

  it("explains that tool grants do not restrict the public endpoint when publicEndpoint is true", () => {
    const { rerender } = render(
      <ToolNarrowingDialog
        serverId="server-a"
        serverName="Public Tunnel"
        catalog={catalog}
        tools={[]}
        dispositions={[]}
        pending={false}
        publicEndpoint
        onSave={vi.fn<ComponentProps<typeof ToolNarrowingDialog>["onSave"]>()}
        onClose={vi.fn<() => void>()}
      />,
    );
    expect(
      screen.getByText(/does not restrict the public endpoint/i),
    ).toBeTruthy();

    rerender(
      <ToolNarrowingDialog
        serverId="server-a"
        serverName="Private Tunnel"
        catalog={catalog}
        tools={[]}
        dispositions={[]}
        pending={false}
        publicEndpoint={false}
        onSave={vi.fn<ComponentProps<typeof ToolNarrowingDialog>["onSave"]>()}
        onClose={vi.fn<() => void>()}
      />,
    );
    expect(
      screen.queryByText(/does not restrict the public endpoint/i),
    ).toBeNull();
  });
});

it("keeps discovery retry available after searching for an unknown tool", async () => {
  const user = userEvent.setup();
  const retry = vi.fn<() => void>();
  render(
    <ToolNarrowingDialog
      serverId="server-a"
      serverName="Example server"
      toolSource={{ status: "error", retry }}
      tools={[]}
      dispositions={[]}
      pending={false}
      onSave={vi.fn<ComponentProps<typeof ToolNarrowingDialog>["onSave"]>()}
      onClose={vi.fn<() => void>()}
    />,
  );
  const dialog = within(screen.getByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "By tool" }));
  await user.type(dialog.getByPlaceholderText("Search tools"), "unlisted_tool");
  expect(dialog.getByText("Couldn't load this server's tools.")).toBeTruthy();
  await user.click(dialog.getByRole("button", { name: "Retry" }));
  expect(retry).toHaveBeenCalledOnce();
});

it("keeps loading discovery visible while a tool search is active", async () => {
  const user = userEvent.setup();
  const props: ComponentProps<typeof ToolNarrowingDialog> = {
    serverId: "server-a",
    serverName: "Example server",
    tools: [],
    dispositions: [],
    pending: false,
    onSave: vi.fn<ComponentProps<typeof ToolNarrowingDialog>["onSave"]>(),
    onClose: vi.fn<() => void>(),
  };
  const { rerender } = render(
    <ToolNarrowingDialog {...props} toolSource={{ status: "loading" }} />,
  );
  const dialog = within(screen.getByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "By tool" }));
  await user.type(dialog.getByPlaceholderText("Search tools"), "unlisted_tool");
  expect(dialog.getByText("Loading tools…")).toBeTruthy();
  expect(dialog.queryByText("No matching tools or servers")).toBeNull();

  rerender(
    <ToolNarrowingDialog
      {...props}
      catalog={catalog}
      toolSource={{ status: "ready", tools: [] }}
    />,
  );
  expect(dialog.queryByText("Loading tools…")).toBeNull();
  expect(dialog.getByText("No matching tools or servers")).toBeTruthy();
  expect(dialog.queryByRole("checkbox", { name: "read_records" })).toBeNull();
  expect(dialog.queryByRole("checkbox", { name: "search_records" })).toBeNull();
});
