import { act, cleanup, render, screen } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { GramCore } from "@gram/client/core.js";
import { HTTPClient, type Fetcher } from "@gram/client/lib/http.js";
import { GramProvider } from "@gram/client/react-query/_context.js";
import {
  queryKeyWorkloadIdentities,
  useWorkloadIdentities,
} from "@gram/client/react-query/workloadIdentities.js";
import type { WorkloadIdentityPolicy } from "@gram/client/models/components/workloadidentitypolicy.js";
import { Component, type ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { createQueryClient } from "@/contexts/Sdk";
import { useAgentAdmissions } from "./agentAdmissions";

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org_example", projects: [] }),
  useProject: () => ({ id: "project_one", slug: "project-one" }),
}));

afterEach(cleanup);

class Boundary extends Component<
  { children: ReactNode },
  { crashed: boolean }
> {
  override state = { crashed: false };
  static getDerivedStateFromError() {
    return { crashed: true };
  }
  override render() {
    return this.state.crashed ? <p>crashed</p> : this.props.children;
  }
}

// The edit wizard's two observers of one project's policy.
function Wizard() {
  const held = useAgentAdmissions("agent_one");
  const policy = useWorkloadIdentities(
    { gramProject: "project-one" },
    undefined,
    {
      throwOnError: false,
    },
  );
  return (
    <>
      <p>{held.admissions.length} held rule</p>
      {policy.isError && <button type="button">Retry</button>}
    </>
  );
}

it("keeps the edit wizard and its retry when a cached policy fails to refetch", async () => {
  const fetcher = vi.fn<Fetcher>(async () =>
    Response.json(
      {
        fault: true,
        id: "test-error",
        message: "Policy unavailable",
        name: "unexpected",
        temporary: false,
        timeout: false,
      },
      { status: 500 },
    ),
  );
  const sdk = new GramCore({
    serverURL: "https://policy.example",
    httpClient: new HTTPClient({ fetcher }),
    retryConfig: { strategy: "none" },
  });
  // The app's own defaults, which throw a 500 to the error boundary.
  const client = createQueryClient();
  client.setDefaultOptions({
    queries: { ...client.getDefaultOptions().queries, retry: false },
  });
  client.setQueryData(
    queryKeyWorkloadIdentities({ gramProject: "project-one" }),
    {
      issuers: [],
      admissions: [{ id: "admission_one", agentId: "agent_one" }],
    } as unknown as WorkloadIdentityPolicy,
  );

  render(
    <QueryClientProvider client={client}>
      <GramProvider client={sdk}>
        <Boundary>
          <Wizard />
        </Boundary>
      </GramProvider>
    </QueryClientProvider>,
  );
  expect(screen.getByText("1 held rule")).toBeTruthy();

  await act(async () => {
    await client.refetchQueries();
  });

  expect(fetcher).toHaveBeenCalled();
  expect(await screen.findByRole("button", { name: "Retry" })).toBeTruthy();
  expect(screen.getByText("1 held rule")).toBeTruthy();
  expect(screen.queryByText("crashed")).toBeNull();
});
