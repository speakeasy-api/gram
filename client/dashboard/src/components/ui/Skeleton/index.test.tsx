import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { Skeleton } from ".";

afterEach(cleanup);

describe("Skeleton", () => {
  it("forwards extra attributes to the root element", () => {
    render(<Skeleton className="w-24" data-testid="name-skeleton" />);
    expect(screen.getByTestId("name-skeleton").className).toContain("w-24");
  });

  it("forwards extra attributes when it has children", () => {
    render(
      <Skeleton data-testid="rows-skeleton">
        <div className="w-48" />
      </Skeleton>,
    );
    expect(screen.getByTestId("rows-skeleton").children).toHaveLength(1);
  });

  it("keeps its slot and loading status when a caller passes the same attributes", () => {
    // Build them as a plain object, as an untyped caller would.
    const callerAttributes: Record<string, string> = {
      "data-slot": "caller-slot",
      role: "presentation",
      "aria-label": "Caller name",
    };
    render(
      <Skeleton
        label="Loading name"
        data-testid="name-skeleton"
        {...callerAttributes}
      />,
    );

    const skeleton = screen.getByTestId("name-skeleton");
    expect(skeleton.getAttribute("data-slot")).toBe("skeleton");
    expect(screen.getByRole("status", { name: "Loading name" })).toBe(skeleton);
  });
});
