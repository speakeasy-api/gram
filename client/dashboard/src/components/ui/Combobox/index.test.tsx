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
