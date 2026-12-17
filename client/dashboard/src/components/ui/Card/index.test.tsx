import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Card } from ".";

afterEach(cleanup);

describe("Card", () => {
  it("forwards extra attributes to the root element", () => {
    render(
      <Card data-testid="server-card" className="custom">
        <span>GitHub</span>
      </Card>,
    );

    const card = screen.getByTestId("server-card");
    expect(card.textContent).toBe("GitHub");
    // The caller's class is merged with the card's own, not substituted.
    expect(card.className).toContain("custom");
    expect(card.className).toContain("border");
  });
});

describe("Card.Entity", () => {
  it("forwards extra attributes to the root element", () => {
    render(
      <Card.Entity data-testid="entity-card">
        <span>GitHub</span>
      </Card.Entity>,
    );

    expect(screen.getByTestId("entity-card").textContent).toContain("GitHub");
  });

  it("keeps its button semantics when a caller passes the same attributes", () => {
    const onClick = vi.fn<() => void>();
    // Build them as a plain object, as an untyped caller would.
    const callerAttributes: Record<string, string | number> = {
      role: "article",
      tabIndex: -1,
    };
    render(
      <Card.Entity
        onClick={onClick}
        data-testid="entity-card"
        {...callerAttributes}
      >
        <span>GitHub</span>
      </Card.Entity>,
    );

    const card = screen.getByTestId("entity-card");
    expect(card.getAttribute("role")).toBe("button");
    expect(card.tabIndex).toBe(0);
    fireEvent.keyDown(card, { key: "Enter" });
    expect(onClick).toHaveBeenCalledTimes(1);
  });

  it("runs a caller's key handler alongside its own on a clickable card", () => {
    const onClick = vi.fn<() => void>();
    const onKeyDown = vi.fn<(e: React.KeyboardEvent) => void>();
    render(
      <Card.Entity onClick={onClick} onKeyDown={onKeyDown}>
        <span>GitHub</span>
      </Card.Entity>,
    );

    const card = screen.getByRole("button");
    fireEvent.keyDown(card, { key: "ArrowRight" });
    expect(onKeyDown).toHaveBeenCalledTimes(1);
    expect(onClick).not.toHaveBeenCalled();

    fireEvent.keyDown(card, { key: "Enter" });
    expect(onKeyDown).toHaveBeenCalledTimes(2);
    expect(onClick).toHaveBeenCalledTimes(1);

    // A handler that prevents the default keeps the key from activating.
    onKeyDown.mockImplementation((e) => e.preventDefault());
    fireEvent.keyDown(card, { key: "Enter" });
    expect(onClick).toHaveBeenCalledTimes(1);
  });

  it("passes a caller's key handler through on a plain card", () => {
    const onKeyDown = vi.fn<() => void>();
    render(
      <Card.Entity data-testid="entity-card" onKeyDown={onKeyDown}>
        <span>GitHub</span>
      </Card.Entity>,
    );

    fireEvent.keyDown(screen.getByTestId("entity-card"), { key: "ArrowRight" });
    expect(onKeyDown).toHaveBeenCalledTimes(1);
  });
});
