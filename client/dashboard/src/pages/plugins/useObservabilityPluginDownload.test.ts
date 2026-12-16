import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  observabilityCardDownloadErrorMessage,
  observabilityDownloadErrorMessage,
  useObservabilityPluginDownload,
} from "./useObservabilityPluginDownload";

const mocks = vi.hoisted(() => ({ fetch: vi.fn() }));
vi.mock("@/contexts/Fetcher", () => ({ useFetcher: () => mocks }));
const toastError = vi.hoisted(() => vi.fn());
vi.mock("sonner", () => ({ toast: { error: toastError } }));
const revokeObjectURL = vi.fn();

const DISABLED_REASON =
  "Observability is turned off for this project. Turn on the observability plugin on the Plugins page, then try again.";

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  mocks.fetch.mockReset();
  toastError.mockReset();
  revokeObjectURL.mockReset();
  vi.useFakeTimers();
  vi.stubGlobal("URL", {
    createObjectURL: vi.fn(() => "blob:plugin"),
    revokeObjectURL,
  });
});
afterEach(() => {
  cleanup();
  vi.runAllTimers();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("useObservabilityPluginDownload", () => {
  it.each([
    ['attachment; filename="quoted.zip"', "quoted.zip"],
    ["attachment; filename=bare.zip", "bare.zip"],
    [
      "attachment; filename=plain.zip; filename*=UTF-8''personal%20plugin.zip",
      "personal plugin.zip",
    ],
    [null, "fallback.zip"],
    ["attachment; filename*=UTF-8''bad%ZZ.zip", "fallback.zip"],
  ])("uses the download filename from %s", async (header, expected) => {
    mocks.fetch.mockResolvedValue(
      new Response(new Blob(["zip"]), {
        headers: header ? { "Content-Disposition": header } : {},
      }),
    );
    let filename: string | undefined;
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      filename = this.download;
    });
    const { result } = renderHook(() =>
      useObservabilityPluginDownload("claude", "fallback.zip"),
    );
    await act(() => result.current.download());
    expect(filename).toBe(expected);
    expect(mocks.fetch).toHaveBeenCalledWith(
      "/rpc/plugins.downloadObservabilityPlugin?platform=claude",
      {},
    );
    expect(result.current.isDownloading).toBe(false);
    expect(revokeObjectURL).not.toHaveBeenCalled();
    vi.runAllTimers();
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:plugin");
  });

  it("requests the vibe platform package", async () => {
    mocks.fetch.mockResolvedValue(new Response(new Blob(["zip"])));
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const { result } = renderHook(() =>
      useObservabilityPluginDownload("vibe", "observability-vibe.zip"),
    );
    await act(() => result.current.download());
    expect(mocks.fetch).toHaveBeenCalledWith(
      "/rpc/plugins.downloadObservabilityPlugin?platform=vibe",
      {},
    );
  });
});

describe("refused observability plugin downloads", () => {
  it("toasts the server's reason when observability is turned off", async () => {
    mocks.fetch.mockResolvedValue(
      jsonResponse(400, { name: "bad_request", message: DISABLED_REASON }),
    );
    const click = vi
      .spyOn(HTMLAnchorElement.prototype, "click")
      .mockImplementation(() => {});
    const { result } = renderHook(() =>
      useObservabilityPluginDownload("pi", "observability-pi.zip"),
    );
    await act(() => result.current.download());
    expect(toastError).toHaveBeenCalledWith(DISABLED_REASON);
    expect(click).not.toHaveBeenCalled();
    expect(result.current.isDownloading).toBe(false);
  });

  it("keeps the admin copy for a forbidden download", async () => {
    expect(
      await observabilityDownloadErrorMessage(
        jsonResponse(403, { name: "forbidden", message: "forbidden" }),
      ),
    ).toBe("Downloading the observability plugin requires an org admin.");
  });

  it("falls back to the generic copy for a server fault", async () => {
    expect(
      await observabilityDownloadErrorMessage(
        jsonResponse(500, { message: "generate observability plugin package" }),
      ),
    ).toBe("Failed to download observability plugin");
  });
});

describe("observabilityCardDownloadErrorMessage", () => {
  it("shows the server's reason for a support session's 403 instead of the admin copy", async () => {
    const reason =
      "plugin credential issuance is not available while impersonating an organization";
    expect(
      await observabilityCardDownloadErrorMessage(
        jsonResponse(403, { name: "forbidden", message: reason }),
      ),
    ).toBe(reason);
  });

  it("shows the server's reason when observability is turned off", async () => {
    expect(
      await observabilityCardDownloadErrorMessage(
        jsonResponse(400, { name: "bad_request", message: DISABLED_REASON }),
      ),
    ).toBe(DISABLED_REASON);
  });
});
