import { cleanup, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useScrollToSettingsHash } from "./useScrollToSettingsHash";

const scrollWithinPage = vi.hoisted(() => vi.fn());
vi.mock("@/lib/scroll-within-page", () => ({ scrollWithinPage }));

const IDS = ["credentials"];
const ALIASES = { "upstream-credentials": "credentials" };

function Page() {
  useScrollToSettingsHash(IDS, true, ALIASES);
  return <section id="credentials" />;
}

describe("useScrollToSettingsHash", () => {
  afterEach(() => {
    cleanup();
    scrollWithinPage.mockClear();
  });

  it.each(["#credentials", "#upstream-credentials"])(
    "scrolls to the credentials section from %s",
    async (hash) => {
      render(
        <MemoryRouter initialEntries={[`/settings${hash}`]}>
          <Page />
        </MemoryRouter>,
      );

      await waitFor(() => {
        expect(scrollWithinPage).toHaveBeenCalledWith(
          document.getElementById("credentials"),
        );
      });
    },
  );

  it("ignores a hash that names no section", async () => {
    render(
      <MemoryRouter initialEntries={["/settings#elsewhere"]}>
        <Page />
      </MemoryRouter>,
    );

    await new Promise<void>((resolve) => {
      requestAnimationFrame(() => resolve());
    });
    expect(scrollWithinPage).not.toHaveBeenCalled();
  });
});
