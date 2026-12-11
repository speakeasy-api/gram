import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ManagedAgent } from "@gram/client/models/components/managedagent.js";
import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import type { WorkloadAdmission } from "@gram/client/models/components/workloadadmission.js";
import { unrecognized } from "@gram/client/types/unrecognized.js";
import { MemoryRouter } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { AgentFederatedAccess } from "./AgentFederatedAccess";

const mocks = vi.hoisted(() => ({
  update: vi.fn(),
  admissions: [] as WorkloadAdmission[],
  issuers: [] as WorkloadIssuer[],
  isPending: false,
  isError: false,
  withdraw: vi.fn(),
  isWithdrawing: false,
  refetch: vi.fn(),
  catalog: "loaded" as "loaded" | "pending" | "error",
}));

vi.mock("@gram/client/react-query/workloadIdentities.js", () => ({
  useWorkloadIdentities: () => ({
    data: { issuers: mocks.issuers, admissions: mocks.admissions },
    isPending: mocks.isPending,
    isError: mocks.isError,
    refetch: mocks.refetch,
  }),
  invalidateAllWorkloadIdentities: vi.fn(),
}));
vi.mock("@gram/client/react-query/withdrawWorkloadSubject.js", () => ({
  useWithdrawWorkloadSubjectMutation: () => ({
    mutate: mocks.withdraw,
    isPending: mocks.isWithdrawing,
  }),
}));
vi.mock("@gram/client/react-query/updateWorkloadIssuer.js", () => ({
  useUpdateWorkloadIssuerMutation: () => ({
    mutate: mocks.update,
    isPending: false,
  }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) => children,
}));
vi.mock("@/contexts/Sdk", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useSlugs: () => ({ orgSlug: "acme", projectSlug: "default" }),
}));
vi.mock("@/contexts/Auth", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useProject: () => ({ id: "proj_team", slug: "team", name: "Team" }),
}));
vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

// The GitHub Actions entry as the server ships it, with the parts a rule is
// read back through: its issuer, its repository variables and its choices.
const githubActions = {
  key: "github-actions",
  displayName: "GitHub Actions",
  description: "",
  icon: "",
  enabled: true,
  issuer: {
    value: "https://token.actions.githubusercontent.com",
    visibility: "read-only",
  },
  jwksUri: {
    value: "https://token.actions.githubusercontent.com/.well-known/jwks",
    visibility: "hidden",
  },
  variables: [
    ["owner", "[A-Za-z0-9][A-Za-z0-9-]{0,38}(?:@[0-9]+)?"],
    ["repo", "[A-Za-z0-9._-]{1,100}(?:@[0-9]+)?"],
    [
      "branch",
      "[^\\x00-\\x20\\x7f/:*?\\[\\\\^~]+(?:/[^\\x00-\\x20\\x7f/:*?\\[\\\\^~]+)*",
    ],
    ["environment", "[^:*\\x00-\\x1f\\x7f]{1,255}"],
  ].map(([key, pattern]) => ({
    key,
    tier: "rule",
    label: key,
    help: "",
    placeholder: "",
    pattern,
    patternMessage: "",
  })),
  subject: {
    template: "repo:{owner}/{repo}:",
    wildcard: true,
    label: "Whole repository",
    alternatives: [
      {
        key: "branch",
        label: "One branch",
        template: "repo:{owner}/{repo}:ref:refs/heads/{branch}",
        wildcard: false,
      },
      {
        key: "environment",
        label: "One environment",
        template: "repo:{owner}/{repo}:environment:{environment}",
        wildcard: false,
      },
      {
        key: "pull_request",
        label: "Pull requests",
        template: "repo:{owner}/{repo}:pull_request",
        wildcard: false,
      },
    ],
  },
};
// Another catalog entry, standing in for Claude Tag, whose wildcard does cover
// the connected organization. Only its issuer is read here.
const claudeTag = {
  ...githubActions,
  key: "claude-tag",
  displayName: "Claude Tag",
  issuer: { value: "https://issuer.example", visibility: "read-only" },
  jwksUri: {
    value: "https://issuer.example/.well-known/jwks",
    visibility: "hidden",
  },
  variables: [
    {
      key: "org",
      tier: "rule",
      label: "org",
      help: "",
      placeholder: "",
      pattern: "[a-z0-9-]+",
      patternMessage: "",
    },
  ],
  subject: {
    template: "spiffe://example/org/{org}/agent/",
    wildcard: true,
    label: "",
    help: "",
  },
  subjectOptions: undefined,
};
vi.mock("@gram/client/react-query/workloadPlatforms.js", () => ({
  useWorkloadPlatforms: () => ({
    data:
      mocks.catalog === "loaded"
        ? { platforms: [githubActions, claudeTag] }
        : undefined,
    isPending: mocks.catalog === "pending",
    isError: mocks.catalog === "error",
    refetch: vi.fn(),
  }),
}));

const agent = {
  id: "agent_1",
  name: "Release Bot",
  permissions: { read: true, write: true, authorize: true, transfer: true },
} as ManagedAgent;

function admission(over: Partial<WorkloadAdmission> = {}): WorkloadAdmission {
  return {
    id: "adm_1",
    agentId: "agent_1",
    agentName: "Release Bot",
    issuer: "https://issuer.example",
    issuerName: "Claude Tag",
    workloadIssuerId: "iss_1",
    matchKind: "wildcard",
    wildcardActive: true,
    name: "",
    subject: "spiffe://example/org/org-123/agent/*",
    tags: [],
    organizationId: "org_1",
    projectId: "",
    createdAt: new Date(),
    updatedAt: new Date(),
    ...over,
  } as WorkloadAdmission;
}

function renderPanel(subject: ManagedAgent = agent) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const tree = () => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <AgentFederatedAccess agent={subject} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(tree());
  // The hooks are mocked, so a flag flipped mid-test only reaches the panel on
  // a render it did not ask for itself. A fresh element each time, because
  // React bails out of re-rendering the one it already holds.
  return { ...view, redraw: () => view.rerender(tree()) };
}

afterEach(() => {
  cleanup();
  mocks.admissions = [];
  mocks.issuers = [];
  mocks.isPending = false;
  mocks.isError = false;
  mocks.isWithdrawing = false;
  mocks.catalog = "loaded";
  mocks.withdraw.mockReset();
  mocks.refetch.mockReset();
  mocks.update.mockReset();
});

/** The row-level ways back to token reuse, by any name it has had. */
const reuseControlName = /token reuse|issuer policy|More actions/i;

it("warns when a wildcard rule matches any GitHub repository", () => {
  mocks.admissions = [
    admission({
      issuer: "https://token.actions.githubusercontent.com",
      subject: "repo*",
    }),
  ];
  renderPanel();

  expect(screen.getByText("Matches any GitHub repository")).toBeTruthy();
  expect(
    screen.getByText(
      "This rule can allow unintended repositories to authenticate as this agent. Restrict it to the intended owner and repository.",
    ),
  ).toBeTruthy();
});

it("lists only the platforms admitted as this agent", () => {
  mocks.admissions = [
    admission(),
    admission({ id: "adm_2", agentId: "agent_other", issuerName: "Other" }),
  ];
  renderPanel();
  expect(screen.getByText("Claude Tag")).toBeTruthy();
  expect(screen.queryByText("Other")).toBeNull();
});

// The rule is changed in the setup flow's Agent sign-in step, which reads it
// back and replaces it. Someone who may not change the agent is not offered it.
it("links a rule to the step that changes it, for people who can", () => {
  mocks.admissions = [admission()];
  renderPanel();
  expect(
    screen
      .getByRole("link", { name: "Change Claude Tag access" })
      .getAttribute("href"),
  ).toBe("/acme/projects/default/identities/agents/agent_1/edit?step=3");
  cleanup();
  renderPanel({
    ...agent,
    permissions: { ...agent.permissions, write: false },
  });
  expect(
    screen.queryByRole("link", { name: "Change Claude Tag access" }),
  ).toBeNull();
});

it("says so when no platform signs in as the agent", () => {
  renderPanel();
  expect(screen.getByText(/No platform signs in as this agent/)).toBeTruthy();
});

it("withdraws the admission once the removal is confirmed", () => {
  mocks.admissions = [admission()];
  renderPanel();
  fireEvent.click(
    screen.getByRole("button", { name: "Remove Claude Tag access" }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Remove access" }));
  expect(mocks.withdraw).toHaveBeenCalledWith({ request: { id: "adm_1" } });
});

it("does not withdraw anything until the dialog is confirmed", () => {
  mocks.admissions = [admission()];
  renderPanel();
  fireEvent.click(
    screen.getByRole("button", { name: "Remove Claude Tag access" }),
  );
  expect(mocks.withdraw).not.toHaveBeenCalled();
});

it("waits rather than claiming nothing signs in while the read is in flight", () => {
  mocks.isPending = true;
  const { container } = renderPanel();
  expect(container.querySelector("[aria-busy=true]")).toBeTruthy();
  expect(screen.queryByText(/No platform signs in as this agent/)).toBeNull();
});

it("says a failed read failed, and retries it", () => {
  mocks.isError = true;
  renderPanel();
  expect(screen.getByText("This panel could not be loaded.")).toBeTruthy();
  expect(screen.queryByText(/No platform signs in as this agent/)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(mocks.refetch).toHaveBeenCalledTimes(1);
});

it("names the removal in flight rather than offering it again", () => {
  mocks.admissions = [admission()];
  const { redraw } = renderPanel();
  fireEvent.click(
    screen.getByRole("button", { name: "Remove Claude Tag access" }),
  );
  mocks.isWithdrawing = true;
  redraw();

  const confirm = screen.getByRole("button", { name: "Removing…" });
  expect((confirm as HTMLButtonElement).disabled).toBe(true);
  expect(screen.queryByRole("button", { name: "Remove access" })).toBeNull();
});

it("flags a disabled GitHub wildcard without reporting active repository coverage", () => {
  mocks.admissions = [
    admission({
      issuer: "https://token.actions.githubusercontent.com",
      subject: "repo*",
      wildcardActive: false,
    }),
  ];
  const { container } = renderPanel();
  expect(container.querySelector(".bg-warning")).toBeTruthy();
  expect(screen.queryByText("Matches any GitHub repository")).toBeNull();
  expect(
    screen.queryByText("This rule can trust any GitHub repository"),
  ).toBeNull();
});

// An inert wildcard matches nothing, so the row says that in words rather
// than describing what it would cover.
it("says an inactive wildcard admits nothing", () => {
  mocks.admissions = [
    admission({
      issuer: "https://token.actions.githubusercontent.com",
      issuerName: "GitHub Actions",
      subject: "repo:acme/payments-api:*",
      wildcardActive: false,
    }),
  ];
  renderPanel();
  expect(
    screen.getByText(
      "Admits nothing: Speakeasy no longer accepts wildcard rules from this issuer",
    ),
  ).toBeTruthy();
  expect(screen.queryByText(/^Every job in acme\/payments-api/)).toBeNull();
});

// Reading the rule back trims the organization ID, but the rule matches the
// space before /agent/, so it is not the setup's own wildcard.
it("stays neutral about a wildcard that reads back only once trimmed", () => {
  mocks.admissions = [
    admission({ subject: "spiffe://example/org/org-123 /agent/*" }),
  ];
  renderPanel();
  expect(screen.getByText("Any workload this rule matches")).toBeTruthy();
  expect(
    screen.queryByText("Any workload in the connected organization"),
  ).toBeNull();
});

it.each([
  ["exact", "One workload"],
  ["wildcard", "Any workload in the connected organization"],
  [unrecognized("future_match"), "Unknown workload coverage"],
] as const)(
  "describes %s admission coverage without guessing",
  (matchKind, label) => {
    mocks.admissions = [admission({ matchKind })];
    const { container } = renderPanel();
    expect(screen.getByText(label)).toBeTruthy();
    expect(container.querySelector(".bg-warning")).toBeNull();
    if (matchKind !== "exact" && matchKind !== "wildcard") {
      expect(screen.queryByText("One workload")).toBeNull();
      expect(
        screen.queryByText("Any workload in the connected organization"),
      ).toBeNull();
      expect(screen.queryByText("future_match")).toBeNull();
    }
  },
);

it.each([
  [
    "repo:acme/payments-api:*",
    "wildcard",
    "Every job in acme/payments-api (matched by name, not ID)",
  ],
  [
    "repo:acme@123/payments-api@456:*",
    "wildcard",
    "Every job in acme/payments-api (repository ID 456)",
  ],
  [
    "repo:acme@123/payments-api@456:environment:production",
    "exact",
    "Jobs in the production environment of acme/payments-api (repository ID 456)",
  ],
  [
    "repo:acme/payments-api:ref:refs/heads/release/v2",
    "exact",
    "Jobs on the release/v2 branch of acme/payments-api (matched by name, not ID), without an environment",
  ],
  [
    "repo:acme/payments-api:environment:production",
    "exact",
    "Jobs in the production environment of acme/payments-api (matched by name, not ID)",
  ],
  // GitHub writes a colon in an environment name as %3A in the subject.
  [
    "repo:acme/payments-api:environment:prod%3Aeast",
    "exact",
    "Jobs in the prod:east environment of acme/payments-api (matched by name, not ID)",
  ],
  // Only GitHub's own uppercase escape: a stored %3a is matched literally.
  [
    "repo:acme/payments-api:environment:prod%3aeast",
    "exact",
    "Jobs in the prod%3aeast environment of acme/payments-api (matched by name, not ID)",
  ],
  [
    "repo:acme/payments-api:pull_request",
    "exact",
    "Pull request jobs in acme/payments-api (matched by name, not ID), without an environment",
  ],
] as const)(
  "says a GitHub Actions rule %s covers one repository, not the organization",
  (subject, matchKind, label) => {
    mocks.admissions = [
      admission({
        issuer: "https://token.actions.githubusercontent.com",
        issuerName: "GitHub Actions",
        subject,
        matchKind,
      }),
    ];
    renderPanel();
    expect(screen.getByText(label)).toBeTruthy();
    expect(
      screen.queryByText("Any workload in the connected organization"),
    ).toBeNull();
  },
);

// The qualifiers that tell two rules apart come at the end of the label, so
// the row wraps it rather than cutting it short.
it("wraps a GitHub Actions rule's label instead of truncating it", () => {
  mocks.admissions = [
    admission({
      issuer: "https://token.actions.githubusercontent.com",
      issuerName: "GitHub Actions",
      subject: "repo:acme/payments-api:ref:refs/heads/release/v2",
      matchKind: "exact",
    }),
  ];
  renderPanel();
  const label = screen.getByText(
    "Jobs on the release/v2 branch of acme/payments-api (matched by name, not ID), without an environment",
  );
  expect(label.className).toContain("break-words");
  expect(label.className).not.toContain("truncate");
});

// A narrower prefix saved under a catalog issuer is not the setup's own
// wildcard, so it is not called organization-wide either.
it("stays neutral about a narrower wildcard under a catalog issuer", () => {
  mocks.admissions = [
    admission({ subject: "spiffe://example/org/org-123/agent/team-*" }),
  ];
  renderPanel();
  expect(screen.getByText("Any workload this rule matches")).toBeTruthy();
  expect(
    screen.queryByText("Any workload in the connected organization"),
  ).toBeNull();
});

// An issuer the catalog does not list may admit only a prefix, so its
// wildcard is not called organization-wide.
it("stays neutral about a wildcard from an issuer the catalog does not list", () => {
  mocks.admissions = [
    admission({
      issuer: "https://idp.example",
      issuerName: "Payments IdP",
      subject: "team:payments:*",
      matchKind: "wildcard",
    }),
  ];
  renderPanel();
  expect(screen.getByText("Any workload this rule matches")).toBeTruthy();
  expect(
    screen.queryByText("Any workload in the connected organization"),
  ).toBeNull();
});

// A wildcard that cannot be read back as one repository must not claim the
// whole organization: the catalog may be loading or failed, or the rule may
// match no template. GitHub puts an ID on both the owner and the repository
// or on neither, so a rule with only one matches no job.
it.each([
  ["something-else:*", "loaded"],
  ["repo:acme@123/payments-api:*", "loaded"],
  ["repo:acme/payments-api@456:*", "loaded"],
  // Reading the rule back trims the owner, but the rule matches the space.
  ["repo:acme /payments-api:*", "loaded"],
  ["repo:acme/payments-api:*", "pending"],
  ["repo:acme/payments-api:*", "error"],
] as const)(
  "stays neutral about a GitHub Actions rule %s it cannot read (catalog %s)",
  (subject, catalog) => {
    mocks.catalog = catalog;
    mocks.admissions = [
      admission({
        issuer: "https://token.actions.githubusercontent.com",
        issuerName: "GitHub Actions",
        subject,
        matchKind: "wildcard",
      }),
    ];
    renderPanel();
    expect(screen.getByText("Any workload this rule matches")).toBeTruthy();
    expect(
      screen.queryByText("Any workload in the connected organization"),
    ).toBeNull();
  },
);

it("keeps token reuse off the rows and flags only an issuer that reuses tokens", () => {
  const issuer: WorkloadIssuer = {
    id: "iss_1",
    name: "Example cluster",
    issuer: "https://cluster.example",
    jwksUri: "https://cluster.example/jwks",
    description: "",
    tags: [],
    allowAssertionReuse: false,
    allowWildcardAdmission: false,
    organizationId: "org_example",
    projectId: "",
    createdAt: new Date(),
    updatedAt: new Date(),
  };
  mocks.issuers = [
    issuer,
    {
      ...issuer,
      id: "iss_2",
      name: "Other cluster",
      allowAssertionReuse: true,
    },
    { ...issuer, id: "iss_unused", name: "Unused cluster" },
  ];
  mocks.admissions = [
    admission({ id: "adm_1", matchKind: "exact", subject: "workload-one" }),
    admission({ id: "adm_2", matchKind: "exact", subject: "workload-two" }),
    admission({
      id: "adm_3",
      workloadIssuerId: "iss_2",
      issuerName: "Other cluster",
    }),
  ];
  renderPanel();
  // The setting waits behind each row's menu, not on the row itself.
  expect(
    screen.queryByRole("button", { name: /token reuse|issuer policy/i }),
  ).toBeNull();
  expect(screen.queryByText(/jti|uti|Assertion reuse/)).toBeNull();
  // Single-use is the default and shows nothing; only the exception is marked.
  expect(screen.getAllByText("Token reuse allowed")).toHaveLength(1);
  expect(
    screen.getByText(
      "Each platform signs in with its own short-lived tokens, so there's no key to store or rotate.",
    ),
  ).toBeTruthy();
  expect(
    screen.getAllByRole("button", { name: /Remove .* access/ }),
  ).toHaveLength(3);
});

it("counts an assistant's running sandboxes on one row instead of listing each", () => {
  const issuer: WorkloadIssuer = {
    id: "iss_kit",
    name: "kit-runtime-00000000000000000000000000000000",
    issuer: "https://container.googleapis.com/v1/example",
    jwksUri: "https://container.googleapis.com/v1/example/openid/jwks",
    description: "",
    tags: ["kit-runtime"],
    allowAssertionReuse: true,
    allowWildcardAdmission: false,
    organizationId: "org_example",
    projectId: "proj_example",
    createdAt: new Date(),
    updatedAt: new Date(),
  };
  mocks.issuers = [issuer];
  mocks.admissions = [
    admission(),
    ...["a", "b", "c"].map((n) =>
      admission({
        id: `adm_kit_${n}`,
        workloadIssuerId: issuer.id,
        issuerName: issuer.name,
        matchKind: "exact",
        name: `kit-runtime-00000000-0000-0000-0000-00000000000${n}-${"0".repeat(32)}`,
        subject: `system:serviceaccount:assistants:kit-${n}`,
        tags: ["kit-runtime"],
      }),
    ),
  ];
  renderPanel();
  expect(screen.getAllByText("Assistant runtime")).toHaveLength(1);
  expect(screen.getByText("3 running sandboxes")).toBeTruthy();
  expect(screen.queryByText(issuer.name)).toBeNull();
  // The runtime needs reuse to work, so its row offers no way to turn it off.
  expect(screen.queryByRole("button", { name: reuseControlName })).toBeNull();
  // Removing one sandbox's sign-in only breaks that sandbox, so only the
  // platform's own row offers it.
  expect(
    screen.getAllByRole("button", { name: /Remove .* access/ }),
  ).toHaveLength(1);
});

it("keeps a customer's own admission on its row when it only carries the runtime tag", () => {
  const issuer: WorkloadIssuer = {
    id: "iss_tagged",
    name: "Build cluster",
    issuer: "https://issuer.example",
    jwksUri: "https://issuer.example/jwks",
    description: "",
    tags: ["kit-runtime"],
    allowAssertionReuse: false,
    allowWildcardAdmission: false,
    organizationId: "org_example",
    projectId: "",
    createdAt: new Date(),
    updatedAt: new Date(),
  };
  mocks.issuers = [issuer];
  mocks.admissions = [
    admission({
      workloadIssuerId: issuer.id,
      issuerName: issuer.name,
      matchKind: "exact",
      tags: ["kit-runtime"],
    }),
  ];
  renderPanel();
  expect(screen.queryByText("Assistant runtime")).toBeNull();
  expect(screen.getByText("Build cluster")).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Remove Build cluster access" }),
  ).toBeTruthy();
});

it("offers no token reuse control for the runtime issuer, even beside an ordinary admission", () => {
  const issuer: WorkloadIssuer = {
    id: "iss_kit",
    name: `kit-runtime-${"0".repeat(32)}`,
    issuer: "https://issuer.example",
    jwksUri: "https://issuer.example/jwks",
    description: "",
    tags: ["kit-runtime"],
    allowAssertionReuse: true,
    allowWildcardAdmission: false,
    organizationId: "org_example",
    projectId: "proj_example",
    createdAt: new Date(),
    updatedAt: new Date(),
  };
  mocks.issuers = [issuer];
  mocks.admissions = [
    admission({
      id: "adm_manual",
      workloadIssuerId: issuer.id,
      issuerName: issuer.name,
      matchKind: "exact",
      name: "manual",
    }),
    admission({
      id: "adm_kit",
      workloadIssuerId: issuer.id,
      issuerName: issuer.name,
      matchKind: "exact",
      name: `kit-runtime-00000000-0000-0000-0000-000000000001-${"0".repeat(32)}`,
    }),
  ];
  renderPanel();
  expect(screen.getByText("Assistant runtime")).toBeTruthy();
  // Not even from the ordinary admission that shares the runtime's issuer.
  expect(screen.queryByRole("button", { name: reuseControlName })).toBeNull();
  expect(screen.getAllByText("Token reuse allowed")).toHaveLength(1);
});

function issuerRow(over: Partial<WorkloadIssuer>): WorkloadIssuer {
  return {
    id: "iss_x",
    name: "Example",
    issuer: "https://example.invalid",
    jwksUri: "https://example.invalid/jwks",
    description: "",
    tags: [],
    allowAssertionReuse: false,
    allowWildcardAdmission: true,
    organizationId: "org_example",
    projectId: "",
    createdAt: new Date(),
    updatedAt: new Date(),
    ...over,
  };
}

it("opens token reuse for the clicked row's issuer, without agent write", () => {
  mocks.issuers = [
    issuerRow({ id: "iss_gha", name: "GitHub Actions" }),
    issuerRow({
      id: "iss_gke",
      name: "GKE cluster",
      issuer: "https://gke.example",
    }),
  ];
  mocks.admissions = [
    admission({
      id: "adm_gha",
      workloadIssuerId: "iss_gha",
      issuerName: "GitHub Actions",
      matchKind: "exact",
    }),
    admission({
      id: "adm_gke",
      workloadIssuerId: "iss_gke",
      issuerName: "GKE cluster",
      issuer: "https://gke.example",
      matchKind: "exact",
    }),
  ];
  // A workload operator who cannot edit the agent: Change is not offered,
  // but each platform's own setting still is.
  renderPanel({
    ...agent,
    permissions: { ...agent.permissions, write: false },
  } as ManagedAgent);
  expect(screen.queryByRole("link", { name: /^Change / })).toBeNull();
  fireEvent.pointerDown(
    screen.getByRole("button", { name: "More actions for GKE cluster" }),
    { button: 0, ctrlKey: false },
  );
  fireEvent.click(screen.getByRole("menuitem", { name: "Token reuse…" }));
  expect(
    screen.getByRole("dialog", { name: "Token reuse for GKE cluster" }),
  ).toBeTruthy();
  fireEvent.click(
    screen.getByRole("checkbox", {
      name: "Let a sign-in token be reused until it expires",
    }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  expect(mocks.update).toHaveBeenCalledWith({
    request: {
      gramProject: "team",
      updateWorkloadIssuerForm: { id: "iss_gke", allowAssertionReuse: true },
    },
  });
});

it("offers Claude Tag's token reuse only to clear an existing opt-in", () => {
  // The catalog's Claude Tag entry reads this issuer URL.
  const tag = issuerRow({
    id: "iss_tag",
    name: "Claude Tag",
    issuer: "https://issuer.example",
  });
  mocks.admissions = [admission({ workloadIssuerId: "iss_tag" })];
  mocks.issuers = [tag];
  const { unmount } = renderPanel();
  expect(screen.queryByRole("button", { name: reuseControlName })).toBeNull();
  unmount();

  mocks.issuers = [{ ...tag, allowAssertionReuse: true }];
  renderPanel();
  fireEvent.pointerDown(
    screen.getByRole("button", { name: "More actions for Claude Tag" }),
    { button: 0, ctrlKey: false },
  );
  fireEvent.click(screen.getByRole("menuitem", { name: "Token reuse…" }));
  const checkbox = screen.getByRole("checkbox", {
    name: "Let a sign-in token be reused until it expires",
  }) as HTMLInputElement;
  fireEvent.click(checkbox);
  expect(checkbox.checked).toBe(false);
  expect(checkbox.disabled).toBe(true);
});
