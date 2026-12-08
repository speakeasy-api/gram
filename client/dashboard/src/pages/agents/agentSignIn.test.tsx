import { cleanup, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { GramCore } from "@gram/client/core.js";
import { HTTPClient } from "@gram/client/lib/http.js";
import { GramProvider } from "@gram/client/react-query/_context.js";
import { queryKeyWorkloadIdentities } from "@gram/client/react-query/workloadIdentities.js";
import { queryKeyWorkloadAgentSignIn } from "@gram/client/react-query/workloadAgentSignIn.js";
import type { AgentWorkloadAdmission } from "@gram/client/models/components/agentworkloadadmission.js";
import type { AgentWorkloadSignIn } from "@gram/client/models/components/agentworkloadsignin.js";
import type { WorkloadAdmission } from "@gram/client/models/components/workloadadmission.js";
import type { WorkloadIdentityPolicy } from "@gram/client/models/components/workloadidentitypolicy.js";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { useAgentSignIn } from "./agentAdmissions";

vi.mock("@/contexts/Auth", () => ({
  // Browsing B.
  useProject: () => ({ id: "project_b", slug: "project-b" }),
}));

afterEach(cleanup);

function rule(over: Partial<AgentWorkloadAdmission>): AgentWorkloadAdmission {
  return {
    id: "rule_one",
    agentId: "agent_a",
    projectId: "project_a",
    projectSlug: "project-a",
    matchKind: "exact",
    wildcardActive: true,
    ...over,
  } as AgentWorkloadAdmission;
}

// As the agent profile counts: a dormant wildcard rule is no way in.
const usable = (admission: WorkloadAdmission) =>
  admission.matchKind !== "wildcard" || admission.wildcardActive;

// The browsed project's policy is already read. The lookup answers with
// `lookup` when given; otherwise it is fetched, and the server fails it.
function signIn(
  lookup?: AgentWorkloadSignIn,
  browsed: WorkloadAdmission[] = [],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(
    queryKeyWorkloadIdentities({ gramProject: "project-b" }),
    { issuers: [], admissions: browsed } as unknown as WorkloadIdentityPolicy,
  );
  if (lookup !== undefined) {
    client.setQueryData(
      queryKeyWorkloadAgentSignIn({ agentId: "agent_a" }),
      lookup,
    );
  }
  const sdk = new GramCore({
    serverURL: "https://policy.example",
    httpClient: new HTTPClient({
      fetcher: vi.fn(async () => new Response("unavailable", { status: 503 })),
    }),
  });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <GramProvider client={sdk}>{children}</GramProvider>
    </QueryClientProvider>
  );
  return renderHook(() => useAgentSignIn("agent_a", usable), { wrapper })
    .result;
}

it("names the project of a rule listed only there", () => {
  const result = signIn({ complete: true, admissions: [rule({})] });
  expect(result.current.state).toBe("elsewhere");
  expect(result.current.elsewhereProjects).toEqual(["project-a"]);
});

it.each([
  ["an organization rule", rule({ projectId: "", projectSlug: "" })],
  [
    "the browsed project's rule",
    rule({ projectId: "project_b", projectSlug: "project-b" }),
  ],
])("holds %s", (_, held) => {
  expect(
    signIn({ complete: true, admissions: [held] }, [held]).current.state,
  ).toBe("held");
});

it("reads a dormant-only agent as having no way in once every project was read", () => {
  const dormant = rule({ matchKind: "wildcard", wildcardActive: false });
  expect(signIn({ complete: true, admissions: [dormant] }).current.state).toBe(
    "none",
  );
});

it("does not call a dormant-only agent unfederated from a partial answer", () => {
  const dormant = rule({ matchKind: "wildcard", wildcardActive: false });
  expect(signIn({ complete: false, admissions: [dormant] }).current.state).toBe(
    "failed",
  );
});

it("reports a failed lookup though the browsed project found no rule", async () => {
  const result = signIn();
  expect(result.current.state).toBe("checking");
  await waitFor(() => expect(result.current.state).toBe("failed"));
});

it("does not count a rule the project's own issuer overrides", () => {
  const overridden = rule({
    projectId: "project_b",
    projectSlug: "project-b",
    shadowed: true,
  });
  expect(
    signIn({ complete: true, admissions: [overridden] }, [overridden]).current
      .state,
  ).toBe("none");
});

it("issues nothing while a rule the lookup found here is missing from this project's read", () => {
  const unlisted = rule({ projectId: "", projectSlug: "" });
  expect(
    signIn({ complete: true, admissions: [unlisted] }, []).current.state,
  ).toBe("failed");
});

it("cannot vouch for a rule with a lookup older than the pin", () => {
  const result = signIn({ complete: true, admissions: [rule({})] });
  expect(result.current.lists("rule_one")).toBe(true);
  expect(result.current.lists("rule_two")).toBe(false);
  expect(result.current.lists("rule_two", Date.now() + 60_000)).toBeUndefined();
});
