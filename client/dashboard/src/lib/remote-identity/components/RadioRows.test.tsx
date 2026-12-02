import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { RadioRows } from "./RadioRows";

const rows = [
  { value: "a", title: "First", description: "A long description." },
];

afterEach(cleanup);

describe("RadioRows", () => {
  it("keeps a description on one line by default", () => {
    render(
      <RadioRows
        label="Pick"
        rows={rows}
        value={null}
        onValueChange={() => {}}
      />,
    );
    const description = screen.getByText("A long description.");
    expect(description.className).toContain("truncate");
    expect(description.closest("label")?.className).not.toContain("min-w-0");
  });

  it("wraps descriptions when asked", () => {
    render(
      <RadioRows
        label="Pick"
        rows={rows}
        value={null}
        onValueChange={() => {}}
        wrapDescriptions
      />,
    );
    const description = screen.getByText("A long description.");
    expect(description.className).not.toContain("truncate");
    expect(description.className).toContain("break-words");
    expect(description.closest("label")?.className).toContain("min-w-0");
  });
});
