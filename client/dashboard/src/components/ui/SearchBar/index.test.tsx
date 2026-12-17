import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SearchBar } from ".";

afterEach(cleanup);

describe("SearchBar", () => {
  it("forwards extra attributes to the input", () => {
    render(
      <SearchBar
        value=""
        onChange={() => {}}
        placeholder="Search servers"
        data-testid="server-search"
        name="q"
      />,
    );

    const input = screen.getByPlaceholderText("Search servers");
    expect(input.getAttribute("data-testid")).toBe("server-search");
    expect(input.getAttribute("name")).toBe("q");
  });

  it("still clears on Escape, even when a caller passes its own key handler", () => {
    const onChange = vi.fn<(value: string) => void>();
    const callerKeyDown = vi.fn<() => void>();
    // Build it as a plain object, as an untyped caller would.
    const callerAttributes: Record<string, unknown> = {
      onKeyDown: callerKeyDown,
    };
    render(
      <SearchBar
        value="github"
        onChange={onChange}
        data-testid="server-search"
        {...callerAttributes}
      />,
    );

    fireEvent.keyDown(screen.getByTestId("server-search"), { key: "Escape" });
    expect(onChange).toHaveBeenCalledWith("");
    expect(callerKeyDown).not.toHaveBeenCalled();
  });

  it("cannot be cleared while read-only", () => {
    const onChange = vi.fn<(value: string) => void>();
    render(<SearchBar value="active" onChange={onChange} readOnly />);

    const input = screen.getByRole("textbox");
    expect(input.hasAttribute("readonly")).toBe(true);
    fireEvent.keyDown(input, { key: "Escape" });
    expect(onChange).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "Clear search" })).toBeNull();
  });

  it("cannot be cleared while disabled", () => {
    const onChange = vi.fn<(value: string) => void>();
    render(<SearchBar value="active" onChange={onChange} disabled />);

    expect(screen.queryByRole("button", { name: "Clear search" })).toBeNull();
  });

  it("does not accept content for the input", () => {
    const onChange = () => {};
    const withChildren = (
      // @ts-expect-error an <input> cannot render children.
      <SearchBar value="" onChange={onChange}>
        text
      </SearchBar>
    );
    const withHtml = (
      <SearchBar
        value=""
        onChange={onChange}
        // @ts-expect-error an <input> cannot render raw HTML.
        dangerouslySetInnerHTML={{ __html: "text" }}
      />
    );
    expect(withChildren).not.toBeNull();
    expect(withHtml).not.toBeNull();
  });
});
