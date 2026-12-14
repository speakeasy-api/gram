import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConfigProvider } from "@/components/ui/context/ConfigContext";
import { CatalogLogo } from "./CatalogLogo";
import { SourceMcpIcon } from "@/components/sources/SourceCard";
const mocks = vi.hoisted(() => ({
  isFetched: true,
  metadata: undefined as undefined | { logoAssetId: string },
  catalog: {
    registrySpecifier: "app.linear/linear",
    iconUrl: "legacy",
    meta: {
      "com.speakeasy.ai/icons": {
        default: { src: "default" },
        dark: { src: "dark" },
      },
    },
  },
}));
vi.mock("@gram/client/react-query/getMcpMetadata.js", () => ({
  useGetMcpMetadata: () => ({
    isFetched: mocks.isFetched,
    data: { metadata: mocks.metadata },
  }),
}));
vi.mock("./useInstalledCatalogServer", () => ({
  useInstalledCatalogServer: () => mocks.catalog,
}));
vi.mock("@/components/asset-image", () => ({
  AssetImage: ({ assetId }: { assetId: string }) => (
    <img alt="custom" src={assetId} />
  ),
}));
beforeEach(() => {
  vi.clearAllMocks();
  mocks.isFetched = true;
  mocks.metadata = undefined;
  mocks.catalog.meta["com.speakeasy.ai/icons"].dark.src = "dark";
});
afterEach(cleanup);

describe("catalog branding", () => {
  it("reacts to active theme and live catalog updates without inversion", () => {
    const view = (theme: "light" | "dark") => (
      <ConfigProvider theme={theme} setTheme={() => {}}>
        <SourceMcpIcon mcpServerId="server" className="size-8" />
      </ConfigProvider>
    );
    const { rerender, container } = render(view("light"));
    expect(container.querySelector("img")!.getAttribute("src")).toBe("default");
    rerender(view("dark"));
    expect(container.querySelector("img")!.getAttribute("src")).toBe("dark");
    expect(container.querySelector("img")!.className).not.toContain("invert");
    mocks.catalog.meta["com.speakeasy.ai/icons"].dark.src = "updated";
    rerender(view("dark"));
    expect(container.querySelector("img")!.getAttribute("src")).toBe("updated");
    mocks.metadata = { logoAssetId: "custom-asset" };
    rerender(view("dark"));
    expect(container.querySelector("img")!.getAttribute("src")).toBe(
      "custom-asset",
    );
  });
  it("preserves placeholder for dark-only logos in light theme", () => {
    render(
      <CatalogLogo
        server={{
          registrySpecifier: "test",
          meta: { "com.speakeasy.ai/icons": { dark: { src: "dark" } } },
        }}
        fallback={<span>placeholder</span>}
      />,
    );
    expect(screen.getByText("placeholder")).toBeTruthy();
  });

  it("tries the server icon after a curated image fails, then uses the caller's fallback", () => {
    render(
      <CatalogLogo
        server={mocks.catalog}
        alt="Example server"
        className="size-8"
        fallback={<span>placeholder</span>}
      />,
    );
    const curated = screen.getByRole("img", { name: "Example server" });
    expect(curated.getAttribute("src")).toBe("default");
    fireEvent.error(curated);

    const serverIcon = screen.getByRole("img", { name: "Example server" });
    expect(serverIcon.getAttribute("src")).toBe("legacy");
    expect(serverIcon.className).toBe("size-8");
    expect(screen.queryByText("placeholder")).toBeNull();
    fireEvent.error(serverIcon);

    expect(screen.getByText("placeholder")).toBeTruthy();
    expect(screen.queryByRole("img")).toBeNull();
  });

  it("does not retry the same URL when both sources point to it", () => {
    render(
      <CatalogLogo
        server={{ ...mocks.catalog, iconUrl: "default" }}
        alt="Example server"
      />,
    );
    fireEvent.error(screen.getByRole("img", { name: "Example server" }));
    expect(screen.queryByRole("img")).toBeNull();
  });

  it("tries new image sources after failures", () => {
    const view = (theme: "light" | "dark", iconUrl: string) => (
      <ConfigProvider theme={theme} setTheme={() => {}}>
        <CatalogLogo
          server={{ ...mocks.catalog, iconUrl }}
          alt="Example server"
          fallback={<span>placeholder</span>}
        />
      </ConfigProvider>
    );
    const getImage = () => screen.getByRole("img", { name: "Example server" });
    const { rerender } = render(view("light", "legacy"));
    fireEvent.error(getImage());
    fireEvent.error(getImage());
    expect(screen.getByText("placeholder")).toBeTruthy();

    rerender(view("light", "replacement"));
    expect(getImage().getAttribute("src")).toBe("replacement");

    rerender(view("dark", "replacement"));
    expect(getImage().getAttribute("src")).toBe("dark");

    rerender(view("light", "replacement"));
    expect(getImage().getAttribute("src")).toBe("default");
  });
});

it("does not render cached curated branding while metadata is pending", () => {
  mocks.metadata = undefined;
  mocks.isFetched = false;
  const { container } = render(
    <SourceMcpIcon mcpServerId="server" className="size-8" />,
  );
  expect(container.querySelector("img")).toBeNull();
});
