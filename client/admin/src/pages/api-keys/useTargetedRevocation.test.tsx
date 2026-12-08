import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";

import { GramAdminError } from "@/lib/gramAdminApi";

import { useTargetedRevocationState } from "./useTargetedRevocation";

const mocks = vi.hoisted(() => ({ revokeAPIKeys: vi.fn() }));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return { ...actual, revokeAPIKeys: mocks.revokeAPIKeys };
});

const pastedKey = "gram_local_ab12c_example_secret_value";
const keyId = "00000000-0000-4000-8000-0000000000a1";

function wrapper({ children }: { children: ReactNode }) {
  return (
    <QueryClientProvider client={new QueryClient()}>
      {children}
    </QueryClientProvider>
  );
}

describe("useTargetedRevocationState", () => {
  it("never keeps a pasted key after a refused single-key revocation", async () => {
    mocks.revokeAPIKeys.mockRejectedValue(
      new GramAdminError(409, {}, "The key changed."),
    );
    const { result } = renderHook(() => useTargetedRevocationState(), {
      wrapper,
    });

    await act(() =>
      result.current.revoke({
        scope: "key",
        values: [pastedKey],
        keyIds: [keyId],
        description: "key gram_local_ab12c…",
        untouched: 0,
      }),
    );

    expect(mocks.revokeAPIKeys).toHaveBeenCalledWith(
      "key",
      [pastedKey],
      [keyId],
    );
    expect(result.current.error).toContain("Nothing was revoked");
    expect(result.current.target).toEqual({
      scope: "key",
      values: [],
      keyIds: [keyId],
      description: "key gram_local_ab12c…",
    });
    const { revoke: _revoke, clear: _clear, ...kept } = result.current;
    expect(JSON.stringify(kept)).not.toContain(pastedKey);
  });
});
