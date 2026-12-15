import { cleanup, render } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  canReadContent: true,
  listChats: vi.fn((): Record<string, unknown> => ({
    data: { chats: [] },
    isPending: false,
  })),
}));

vi.mock("@/hooks/useCanReadContent", () => ({
  useCanReadContent: () => state.canReadContent,
}));
vi.mock("@/contexts/Sdk", () => ({ useSdkClient: () => ({}) }));
vi.mock("@gram/client/react-query/intentGuardrail.js", () => ({
  useIntentGuardrail: () => ({ isError: false, data: undefined }),
}));
vi.mock("@gram/client/react-query/listChats.js", () => ({
  useListChats: state.listChats,
}));
vi.mock("@gram/client/react-query/uploadIntentTranscript.js", () => ({
  useUploadIntentTranscriptMutation: () => ({
    isPending: false,
    mutate: vi.fn(),
  }),
}));
vi.mock("@/pages/chatLogs/transcriptFull", () => ({
  fetchFullTranscript: vi.fn(),
}));

import { Workbench } from "./IntentPolicies";

function Wrapper({ children }: { children: ReactNode }): JSX.Element {
  return (
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

afterEach(cleanup);
beforeEach(() => {
  state.canReadContent = true;
  state.listChats.mockClear();
});

describe("intent policies workbench", () => {
  it("offers upload and analysis when the session can read content", () => {
    const { getByRole } = render(<Workbench />, { wrapper: Wrapper });
    expect(getByRole("button", { name: "Upload transcript" })).toBeTruthy();
    expect(getByRole("button", { name: "Analyze" })).toBeTruthy();
    expect(state.listChats).toHaveBeenLastCalledWith(
      expect.any(Object),
      undefined,
      expect.objectContaining({ enabled: true }),
    );
  });

  it("hides upload and analysis in a session that cannot read content", () => {
    state.canReadContent = false;
    const { queryByRole, getByText } = render(<Workbench />, {
      wrapper: Wrapper,
    });
    expect(queryByRole("button", { name: "Upload transcript" })).toBeNull();
    expect(queryByRole("button", { name: "Analyze" })).toBeNull();
    expect(
      getByText("Replay isn't available in a support session"),
    ).toBeTruthy();
    expect(state.listChats).toHaveBeenLastCalledWith(
      expect.any(Object),
      undefined,
      expect.objectContaining({ enabled: false }),
    );
  });
});
