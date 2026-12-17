import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SimpleTooltip, TooltipProvider } from "@/components/ui/Tooltip";
import { Switch } from ".";

afterEach(cleanup);

describe("Switch", () => {
  it("forwards extra attributes to the switch element", () => {
    render(
      <Switch
        checked={false}
        onCheckedChange={() => {}}
        aria-label="Enable logging"
        data-testid="logging-switch"
        id="logging"
      />,
    );

    const control = screen.getByRole("switch", { name: "Enable logging" });
    expect(control.getAttribute("data-testid")).toBe("logging-switch");
    expect(control.id).toBe("logging");
  });

  it("keeps its own role, state and toggle behaviour", () => {
    const onCheckedChange = vi.fn<(checked: boolean) => void>();
    render(
      <Switch
        checked
        onCheckedChange={onCheckedChange}
        aria-label="Enable logging"
      />,
    );

    const control = screen.getByRole("switch", { name: "Enable logging" });
    expect(control.getAttribute("aria-checked")).toBe("true");
    expect(control.getAttribute("type")).toBe("button");
    fireEvent.click(control);
    expect(onCheckedChange).toHaveBeenCalledWith(false);
  });

  it("ignores a caller's aria-checked, which TypeScript cannot reject", () => {
    // Hyphenated JSX attributes are not checked against the prop type, so
    // build the props as a plain object, as an untyped caller would.
    const callerAttributes: Record<string, string> = {
      "aria-checked": "false",
    };
    render(
      <Switch
        checked
        onCheckedChange={() => {}}
        aria-label="Enable logging"
        {...callerAttributes}
      />,
    );

    const control = screen.getByRole("switch", { name: "Enable logging" });
    expect(control.getAttribute("aria-checked")).toBe("true");
    expect(control.getAttribute("role")).toBe("switch");
  });

  it("opens a wrapping SimpleTooltip and still toggles", async () => {
    const onCheckedChange = vi.fn<(checked: boolean) => void>();
    render(
      <TooltipProvider>
        <SimpleTooltip tooltip="Pause or resume this stream">
          <Switch
            checked={false}
            onCheckedChange={onCheckedChange}
            aria-label="Stream enabled"
          />
        </SimpleTooltip>
      </TooltipProvider>,
    );

    const control = screen.getByRole("switch", { name: "Stream enabled" });
    fireEvent.focus(control);
    const tooltip = await screen.findByRole("tooltip");
    expect(tooltip.textContent).toBe("Pause or resume this stream");

    fireEvent.click(control);
    expect(onCheckedChange).toHaveBeenCalledWith(true);
  });
});
