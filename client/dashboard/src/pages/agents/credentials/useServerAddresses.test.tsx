import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { waitForHookState } from "@/test/waitForHookState";
import { useServerAddresses } from "./useServerAddresses";

type Form = { agentId: string; mcpServerIds: string[] };
type Answer = { servers: Array<{ mcpServerId: string; gateways: never[] }> };
const api = vi.hoisted(() => ({
  requests: [] as Form[],
  answer: (_form: Form): Promise<Answer> => Promise.resolve({ servers: [] }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({
    agents: {
      listServerAddresses: (request: {
        listAgentServerAddressesForm: Form;
      }) => {
        api.requests.push(request.listAgentServerAddressesForm);
        return api.answer(request.listAgentServerAddressesForm);
      },
    },
  }),
}));

afterEach(() => {
  cleanup();
  api.requests = [];
  api.answer = () => Promise.resolve({ servers: [] });
});

const answered = (...ids: string[]): Answer => ({
  servers: ids.map((mcpServerId) => ({
    mcpServerId,
    address: { url: `https://mcp.example.com/mcp/${mcpServerId}` },
    gateways: [],
  })),
});
const refusal = () =>
  new GramError("forbidden", {
    response: new Response(null, { status: 403 }),
    request: new Request("https://speakeasy.example.com"),
    body: "",
  });

function render(
  agentId: string | undefined,
  serverIds: string[],
  client = new QueryClient(),
) {
  return renderHook(
    (props: { ids: string[] }) => useServerAddresses(agentId, props.ids),
    {
      initialProps: { ids: serverIds },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    },
  );
}

it("asks once for every server on the list and answers by server", async () => {
  api.answer = (form) => Promise.resolve(answered(...form.mcpServerIds));

  const { result } = render("agent", ["linear", "github", "linear"]);

  expect(result.current.status).toBe("waiting");
  expect(result.current.byServer.size).toBe(0);
  await waitForHookState(() => expect(result.current.status).toBe("ready"));
  expect(api.requests).toEqual([
    { agentId: "agent", mcpServerIds: ["github", "linear"] },
  ]);
  expect(result.current.byServer.get("linear")?.address?.url).toBe(
    "https://mcp.example.com/mcp/linear",
  );
});

it("asks nothing without an agent or without servers", () => {
  expect(render(undefined, ["linear"]).result.current.status).toBe("waiting");
  expect(render("agent", []).result.current.status).toBe("waiting");
  expect(api.requests).toEqual([]);
});

it("leaves out a server the answer does not name", async () => {
  api.answer = () => Promise.resolve(answered("linear"));

  const { result } = render("agent", ["linear", "hidden"]);

  await waitForHookState(() => expect(result.current.status).toBe("ready"));
  expect(result.current.byServer.has("hidden")).toBe(false);
});

it("tells a refusal from a failure, and gives no address in either", async () => {
  api.answer = () => Promise.reject(refusal());
  const refused = render("agent", ["linear"]);
  await waitForHookState(() =>
    expect(refused.result.current.status).toBe("refused"),
  );
  expect(refused.result.current.byServer.size).toBe(0);

  api.answer = () => Promise.reject(new Error("network"));
  const failed = render("agent", ["github"]);
  await waitForHookState(() =>
    expect(failed.result.current.status).toBe("failed"),
  );
  expect(failed.result.current.byServer.size).toBe(0);
});

it("drops an earlier answer when a later read fails, and reads again on retry", async () => {
  api.answer = () => Promise.resolve(answered("linear"));
  const { result } = render("agent", ["linear"]);
  await waitForHookState(() => expect(result.current.status).toBe("ready"));

  // The server was disabled, and the read that would say so fails.
  api.answer = () => Promise.reject(new Error("network"));
  act(() => result.current.retry());
  await waitForHookState(() => expect(result.current.status).toBe("failed"));
  expect(result.current.byServer.size).toBe(0);

  api.answer = () => Promise.resolve(answered("linear"));
  act(() => result.current.retry());
  await waitForHookState(() => expect(result.current.status).toBe("ready"));
  expect(result.current.byServer.has("linear")).toBe(true);
});

it("keeps no address from the list as it was when a server is added", async () => {
  let release: (answer: Answer) => void = () => {};
  api.answer = () => Promise.resolve(answered("linear"));
  const { result, rerender } = render("agent", ["linear"]);
  await waitForHookState(() => expect(result.current.status).toBe("ready"));

  api.answer = () =>
    new Promise((resolve) => {
      release = resolve;
    });
  rerender({ ids: ["linear", "github"] });
  // A new question: the old answer is not shown while it is out.
  expect(result.current.status).toBe("waiting");
  expect(result.current.byServer.size).toBe(0);

  await act(async () => release(answered("linear", "github")));
  await waitForHookState(() => expect(result.current.status).toBe("ready"));
  expect(result.current.byServer.size).toBe(2);
});

it("fails the whole read when one page of a long list fails", async () => {
  const ids = Array.from({ length: 150 }, (_, index) => `server-${index}`);
  api.answer = (form) =>
    form.mcpServerIds.length === 100
      ? Promise.resolve(answered(...form.mcpServerIds))
      : Promise.reject(new Error("network"));

  const { result } = render("agent", ids);

  await waitForHookState(() => expect(result.current.status).toBe("failed"));
  expect(api.requests.map((form) => form.mcpServerIds.length)).toEqual([
    100, 50,
  ]);
  expect(result.current.byServer.size).toBe(0);
});
