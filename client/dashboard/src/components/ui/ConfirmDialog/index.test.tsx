import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { ConfirmDialog } from ".";

afterEach(cleanup);

function renderDialog(extra: Record<string, string>) {
  render(
    <ConfirmDialog
      open
      onOpenChange={() => {}}
      title="Delete server"
      description="This removes the server for everyone."
      confirmLabel="Delete"
      onConfirm={() => {}}
      {...extra}
    />,
  );
  return screen.getByRole("dialog", { name: "Delete server" });
}

describe("ConfirmDialog", () => {
  it("forwards extra attributes to the dialog element", () => {
    const dialog = renderDialog({ "data-testid": "delete-server-dialog" });
    expect(dialog.getAttribute("data-testid")).toBe("delete-server-dialog");
  });

  it("keeps its role and title and description links when a caller passes the same attributes", () => {
    // Hyphenated JSX attributes are not checked against the prop type, so
    // build them as a plain object, as an untyped caller would.
    const dialog = renderDialog({
      id: "caller-id",
      role: "region",
      "aria-labelledby": "caller-label",
      "aria-describedby": "caller-description",
      "data-state": "closed",
    });

    expect(dialog.getAttribute("role")).toBe("dialog");
    expect(dialog.id).not.toBe("caller-id");
    expect(dialog.getAttribute("data-state")).toBe("open");
    const describedBy = dialog.getAttribute("aria-describedby") ?? "";
    expect(document.getElementById(describedBy)?.textContent).toBe(
      "This removes the server for everyone.",
    );
  });
});
