import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CopyButton } from ".";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("CopyButton", () => {
  it("reports a copy only after the clipboard write succeeds", async () => {
    const user = userEvent.setup();
    const write = vi
      .spyOn(navigator.clipboard, "writeText")
      .mockResolvedValue(undefined);
    const onCopy = vi.fn<() => void>();
    render(<CopyButton text="https://example.test/mcp" onCopy={onCopy} />);

    await user.click(screen.getByRole("button", { name: "Copy" }));

    expect(write).toHaveBeenCalledWith("https://example.test/mcp");
    expect(onCopy).toHaveBeenCalledOnce();
  });

  it("does not report a copy while the clipboard write is pending", async () => {
    const user = userEvent.setup();
    let finishWrite: () => void = () => undefined;
    vi.spyOn(navigator.clipboard, "writeText").mockReturnValue(
      new Promise<void>((resolve) => {
        finishWrite = resolve;
      }),
    );
    const onCopy = vi.fn<() => void>();
    const { container } = render(
      <CopyButton text="https://example.test/mcp" onCopy={onCopy} />,
    );

    await user.click(screen.getByRole("button", { name: "Copy" }));

    expect(onCopy).not.toHaveBeenCalled();
    expect(container.querySelector(".lucide-check")).toBeNull();

    await act(async () => {
      finishWrite();
    });

    expect(onCopy).toHaveBeenCalledOnce();
    expect(container.querySelector(".lucide-check")).not.toBeNull();
  });

  it("says it could not copy when the clipboard write fails", async () => {
    const user = userEvent.setup();
    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(
      new DOMException("Write permission denied", "NotAllowedError"),
    );
    const onCopy = vi.fn<() => void>();
    render(<CopyButton text="https://example.test/mcp" onCopy={onCopy} />);

    await user.click(screen.getByRole("button", { name: "Copy" }));

    await screen.findByRole("button", { name: "Couldn't copy" });
    expect(onCopy).not.toHaveBeenCalled();
  });
});
