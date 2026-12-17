import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MoreActions } from ".";

afterEach(cleanup);

describe("MoreActions", () => {
  it("renders a separator only before actions that request one", () => {
    render(
      <MoreActions
        actions={[
          { label: "Inspect", onClick: vi.fn<() => void>() },
          {
            label: "Edit",
            onClick: vi.fn<() => void>(),
            separatorBefore: false,
          },
          {
            label: "Delete",
            onClick: vi.fn<() => void>(),
            separatorBefore: true,
          },
        ]}
      />,
    );
    fireEvent.pointerDown(screen.getByRole("button", { name: "Open menu" }), {
      button: 0,
      ctrlKey: false,
    });

    const separators = screen.getAllByRole("separator");
    expect(separators).toHaveLength(1);
    expect(separators[0]?.previousElementSibling).toBe(
      screen.getByRole("menuitem", { name: "Edit" }),
    );
    expect(separators[0]?.nextElementSibling).toBe(
      screen.getByRole("menuitem", { name: "Delete" }),
    );
  });

  it("restores trigger focus when an ordinary menu close finishes", async () => {
    render(<MoreActions actions={[{ label: "Inspect", onClick: () => {} }]} />);
    const trigger = screen.getByRole("button", { name: "Open menu" });
    trigger.focus();
    fireEvent.pointerDown(trigger, { button: 0, ctrlKey: false });

    const item = screen.getByRole("menuitem", { name: "Inspect" });
    item.focus();
    fireEvent.keyDown(item, { key: "Escape" });

    await waitFor(() => expect(document.activeElement).toBe(trigger));
  });

  it("waits to restore focus until loading and disabled are both false", () => {
    const { rerender } = render(
      <MoreActions
        actions={[{ label: "Inspect", onClick: () => {} }]}
        triggerLoading
        triggerDisabled
      />,
    );
    const trigger = screen.getByRole("button", {
      name: "Action in progress",
    });
    const focus = vi.spyOn(trigger, "focus");

    rerender(
      <MoreActions
        actions={[{ label: "Inspect", onClick: () => {} }]}
        triggerLoading={false}
        triggerDisabled
      />,
    );

    expect(focus).not.toHaveBeenCalled();

    rerender(
      <MoreActions
        actions={[{ label: "Inspect", onClick: () => {} }]}
        triggerLoading={false}
        triggerDisabled={false}
      />,
    );

    expect(focus).toHaveBeenCalledTimes(1);
  });

  it("forwards extra attributes to the trigger", () => {
    render(
      <MoreActions
        actions={[{ label: "Inspect", onClick: () => {} }]}
        data-testid="row-actions"
        aria-describedby="row-hint"
      />,
    );

    const trigger = screen.getByRole("button", { name: "Open menu" });
    expect(trigger.getAttribute("data-testid")).toBe("row-actions");
    expect(trigger.getAttribute("aria-describedby")).toBe("row-hint");
  });

  it("keeps the trigger's menu wiring when a caller passes the same attributes", () => {
    // Hyphenated JSX attributes are not checked against the prop type, so
    // build them as a plain object, as an untyped caller would.
    const callerAttributes: Record<string, string> = {
      id: "caller-id",
      role: "link",
      "aria-expanded": "true",
      "aria-haspopup": "false",
      "aria-controls": "caller-menu",
      "data-state": "open",
    };
    render(
      <MoreActions
        actions={[{ label: "Inspect", onClick: () => {} }]}
        triggerAriaLabel="Actions for Alex Morgan"
        {...callerAttributes}
      />,
    );

    const trigger = screen.getByRole("button", {
      name: "Actions for Alex Morgan",
    });
    expect(trigger.id).not.toBe("caller-id");
    expect(trigger.getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(trigger.getAttribute("data-state")).toBe("closed");

    fireEvent.pointerDown(trigger, { button: 0, ctrlKey: false });

    const menu = screen.getByRole("menu", { name: "Actions for Alex Morgan" });
    expect(trigger.getAttribute("aria-controls")).toBe(menu.id);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
  });

  it("takes the trigger's name from a caller's aria-labelledby", () => {
    render(
      <>
        <span id="row-name">Alex Morgan</span>
        <MoreActions
          actions={[{ label: "Inspect", onClick: () => {} }]}
          aria-labelledby="row-name"
        />
      </>,
    );

    const trigger = screen.getByRole("button", { name: "Alex Morgan" });
    fireEvent.pointerDown(trigger, { button: 0, ctrlKey: false });

    // The menu is still labelled by its trigger.
    expect(screen.getByRole("menu").getAttribute("aria-labelledby")).toBe(
      trigger.id,
    );
  });

  it("names row triggers and returns keyboard focus after closing", async () => {
    const user = userEvent.setup();
    render(
      <MoreActions
        triggerAriaLabel="Actions for Alex Morgan"
        actions={[{ label: "New killswitch…", onClick: () => {} }]}
      />,
    );

    const trigger = screen.getByRole("button", {
      name: "Actions for Alex Morgan",
    });
    trigger.focus();
    await user.keyboard("{Enter}");
    expect(
      await screen.findByRole("menuitem", { name: "New killswitch…" }),
    ).not.toBeNull();
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(trigger);
  });
});
