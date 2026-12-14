import { cleanup, fireEvent, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router";
import { ConfigProvider } from "@/components/ui/context/ConfigContext";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { ServerCard } from "./ServerCard";
import { ServerTableRow } from "./ServerTableRow";
import type { CatalogServer } from "./hooks";
import type { CatalogTeamUsage } from "./team-usage";

vi.mock("@/components/icon-dither", () => ({
  useIconDither: () => ({ canvasRef: null, start: () => {}, stop: () => {} }),
}));

const server = {
  registrySpecifier: "test/server",
  version: "1",
  description: "Example server",
  supportsDcr: false,
  meta: { "com.speakeasy.ai/icons": { dark: { src: "dark-logo" } } },
} as CatalogServer;

const fallbackSelector = 'svg.lucide-server[aria-hidden="true"]';

afterEach(cleanup);
describe.each([
  ["card", ServerCard],
  ["row", ServerTableRow],
] as const)("catalog tile %s", (kind, Component) => {
  const view = ({
    theme = "light",
    teamUsage,
  }: { theme?: "light" | "dark"; teamUsage?: CatalogTeamUsage } = {}) => {
    const tile = (
      <Component
        server={server}
        detailHref="/catalog/test"
        installState="unknown"
        onAdd={() => {}}
        showTeamUsage
        teamUsage={teamUsage}
      />
    );
    const content =
      kind === "row" ? (
        <table>
          <tbody>{tile}</tbody>
        </table>
      ) : (
        tile
      );
    return (
      <MemoryRouter>
        <TooltipProvider>
          <ConfigProvider theme={theme} setTheme={() => {}}>
            {content}
          </ConfigProvider>
        </TooltipProvider>
      </MemoryRouter>
    );
  };

  it("shows the server glyph when there is no logo for the active theme", () => {
    const { container, getByRole, queryByRole, rerender } = render(view());
    expect(container.querySelector(fallbackSelector)).not.toBeNull();
    expect(queryByRole("img")).toBeNull();

    rerender(view({ theme: "dark" }));
    expect(container.querySelector(fallbackSelector)).toBeNull();
    expect(
      getByRole("img", { name: server.registrySpecifier }).getAttribute("src"),
    ).toBe("dark-logo");
  });

  it("shows the server glyph when the logo fails to load", () => {
    const { container, getByRole, queryByRole } = render(
      view({ theme: "dark" }),
    );
    fireEvent.error(getByRole("img", { name: server.registrySpecifier }));
    expect(container.querySelector(fallbackSelector)).not.toBeNull();
    expect(queryByRole("img")).toBeNull();
  });

  it("shows the team's usage once it arrives", () => {
    const { queryByText, rerender } = render(view());
    expect(queryByText(/Used by/)).toBeNull();
    rerender(view({ teamUsage: { userCount: 5, callCount: 51 } }));
    expect(queryByText("Used by 5 people · 51 calls")).not.toBeNull();
  });
});
