import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { Combobox } from ".";

const items = [
  "Development",
  "Staging",
  "Production",
  "Preview",
  "Testing",
].map((label) => ({ value: label.toLowerCase(), label }));

function search(text: string, filter?: (v: string, s: string) => number) {
  render(
    <Combobox
      items={items}
      selected={undefined}
      onSelectionChange={() => undefined}
      filter={filter}
    >
      Pick one
    </Combobox>,
  );
  fireEvent.click(screen.getByRole("combobox"));
  fireEvent.change(screen.getByPlaceholderText("Search..."), {
    target: { value: text },
  });
  return screen.queryAllByRole("option").map((option) => option.textContent);
}

afterEach(cleanup);

describe("Combobox search", () => {
  it("scores fuzzily by default", () => {
    expect(search("dvl")).toContain("Development");
  });

  it("uses the filter it is given instead", () => {
    expect(search("dvl", () => 0)).toEqual([]);
  });
});

describe("Combobox trigger attributes", () => {
  it("forwards extra attributes to the trigger", () => {
    render(
      <Combobox
        items={items}
        selected={undefined}
        onSelectionChange={() => undefined}
        data-testid="environment-picker"
        aria-label="Environment"
      >
        Pick one
      </Combobox>,
    );

    const trigger = screen.getByRole("combobox", { name: "Environment" });
    expect(trigger.getAttribute("data-testid")).toBe("environment-picker");
  });

  it("takes its name from a visible label through aria-labelledby", () => {
    render(
      <>
        <span id="environment-label">Environment</span>
        <Combobox
          items={items}
          selected={items[2]}
          onSelectionChange={() => undefined}
          aria-labelledby="environment-label"
        >
          Production
        </Combobox>
      </>,
    );

    expect(
      screen.getByRole("combobox", { name: "Environment" }),
    ).not.toBeNull();
  });

  it("keeps the trigger's own wiring when a caller passes the same attributes", () => {
    // Hyphenated JSX attributes are not checked against the prop type, so
    // build them as a plain object, as an untyped caller would.
    const callerAttributes: Record<string, string> = {
      role: "button",
      "aria-expanded": "true",
      "aria-haspopup": "false",
      "aria-controls": "caller-list",
      "data-state": "open",
    };
    render(
      <Combobox
        items={items}
        selected={undefined}
        onSelectionChange={() => undefined}
        id="environment"
        {...callerAttributes}
      >
        Pick one
      </Combobox>,
    );

    const trigger = screen.getByRole("combobox");
    expect(trigger.id).toBe("environment");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(trigger.getAttribute("aria-haspopup")).toBe("dialog");
    expect(trigger.getAttribute("data-state")).toBe("closed");

    fireEvent.click(trigger);

    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(trigger.getAttribute("aria-controls")).not.toBe("caller-list");
    expect(trigger.getAttribute("aria-controls")).toBe(
      screen.getByRole("dialog").id,
    );
  });
});
