import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import type { AgentWorkloadAdmission } from "@gram/client/models/components/agentworkloadadmission.js";
import type { WorkloadAdmission } from "@gram/client/models/components/workloadadmission.js";
import { useWorkloadIdentities } from "@gram/client/react-query/workloadIdentities.js";
import { useWorkloadAgentSignIn } from "@gram/client/react-query/workloadAgentSignIn.js";
import { useProject } from "@/contexts/Auth";

/**
 * The platforms whose own tokens sign in as this agent, as one project's
 * policy lists them.
 *
 * An admission names an agent, so this is a filter rather than a request for
 * a slice the server does not offer.
 */
export function useAgentAdmissions(
  agentID: string,
  /**
   * The project whose policy to read, when not the one being browsed. Its
   * rules are listed for reading only: they are changed in that project.
   */
  projectSlug?: string,
): {
  admissions: WorkloadAdmission[];
  /** Every rule the read listed, whichever agent it names. */
  allAdmissions: WorkloadAdmission[];
  issuers: WorkloadIssuer[];
  isPending: boolean;
  isError: boolean;
  isFetching: boolean;
  /** When the read last answered; 0 before it has. */
  dataUpdatedAt: number;
  /**
   * Whether the agent's rules are known. A cached rule stays known through a
   * failed refresh, but cached absence does not: a rule may have been added
   * since, so an empty list counts only once a refresh has succeeded.
   */
  loaded: boolean;
  refetch: () => void;
} {
  // The server reports an admission with no agent assigned as `agentId: ""`,
  // so matching on an empty id would read a stray unassigned rule as this
  // agent's. The new-agent flow asks with an empty id until the agent exists.
  const known = agentID !== "";
  // Keyed by the project, as the server answers for the project it is asked
  // about: a cached answer for another project would offer its rules here.
  const project = useProject();
  const identities = useWorkloadIdentities(
    { gramProject: projectSlug ?? project.slug },
    undefined,
    // Shared with the setup's policy read, which retries a failed refetch
    // inline; thrown, it would unmount that retry with the wizard.
    { enabled: known, throwOnError: false },
  );
  if (!known) {
    return {
      admissions: [],
      allAdmissions: [],
      issuers: [],
      // Nothing was asked for, so nothing is in flight and nothing failed.
      isPending: false,
      isError: false,
      isFetching: false,
      dataUpdatedAt: 0,
      loaded: true,
      refetch: () => {},
    };
  }
  const allAdmissions = identities.data?.admissions ?? [];
  const admissions = allAdmissions.filter(
    (admission) => admission.agentId === agentID,
  );
  return {
    issuers: identities.data?.issuers ?? [],
    admissions,
    allAdmissions,
    isPending: identities.isPending,
    isError: identities.isError,
    isFetching: identities.isFetching,
    dataUpdatedAt: identities.dataUpdatedAt,
    loaded:
      identities.data !== undefined &&
      (admissions.length > 0 ||
        (!identities.isError && !identities.isFetching)),
    refetch: () => void identities.refetch(),
  };
}

/**
 * How an agent signs in, from the server's lookup of every rule naming it,
 * whichever project holds the rule. The browsed project's own read stays the
 * one the forms edit.
 *
 * - `held`: the organization or the browsed project has a rule that counts.
 * - `elsewhere`: only other projects do; they are changed there.
 * - `none`: the lookup read every project and found none that counts.
 * - `checking` / `failed`: absence cannot be told yet, or could not be told.
 */
export type AgentSignIn = "held" | "elsewhere" | "none" | "checking" | "failed";

export function useAgentSignIn(
  agentID: string,
  /** Which rules count as a way in. All of them, unless narrowed. */
  counts: (admission: WorkloadAdmission) => boolean = () => true,
): {
  state: AgentSignIn;
  /** The browsed project's read: the only rules changed here. */
  browsed: ReturnType<typeof useAgentAdmissions>;
  /** For `elsewhere`, the slugs of the projects whose rules count. */
  elsewhereProjects: string[];
  /**
   * Whether the lookup settled, since `since` when given, and still lists
   * this rule for the agent; undefined while it cannot tell.
   */
  lists: (admissionID: string, since?: number) => boolean | undefined;
  retry: () => void;
} {
  const project = useProject();
  const known = agentID !== "";
  const browsed = useAgentAdmissions(agentID);
  const lookup = useWorkloadAgentSignIn({ agentId: agentID }, undefined, {
    enabled: known,
    throwOnError: false,
  });
  const retry = () => {
    browsed.refetch();
    void lookup.refetch();
  };
  const settled =
    lookup.data !== undefined && !lookup.isError && !lookup.isFetching;
  const lists = (admissionID: string, since = 0) =>
    settled && lookup.dataUpdatedAt >= since
      ? (lookup.data?.admissions ?? []).some((rule) => rule.id === admissionID)
      : undefined;
  if (!known) {
    return { state: "none", browsed, elsewhereProjects: [], lists, retry };
  }

  // A shadowed rule matches nothing: the project's own issuer takes its place.
  const here: AgentWorkloadAdmission[] = [];
  const elsewhere = new Set<string>();
  for (const rule of lookup.data?.admissions ?? []) {
    if (rule.shadowed || !counts(rule)) continue;
    if (rule.projectId === "" || rule.projectId === project.id) here.push(rule);
    else elsewhere.add(rule.projectSlug);
  }
  const elsewhereProjects = [...elsewhere];
  const unsettled = lookup.isError || browsed.isError ? "failed" : "checking";

  let state: AgentSignIn;
  if (here.length > 0) {
    // A held rule is edited from the browsed read, so it waits for that read
    // to list it too; a settled disagreement is not a way to issue a key.
    const browsedIds = new Set(browsed.admissions.map((row) => row.id));
    const listed = here.some((rule) => browsedIds.has(rule.id));
    if (listed) state = "held";
    else if (!browsed.loaded || browsed.isFetching || lookup.isFetching)
      state = unsettled;
    else state = "failed";
  } else if (elsewhereProjects.length > 0) state = "elsewhere";
  // Cached absence does not count: a rule may have been added since.
  else if (!settled) state = unsettled;
  // An incomplete answer cannot rule out a project it did not read.
  else if (!lookup.data?.complete) state = "failed";
  else state = "none";
  return { state, browsed, elsewhereProjects, lists, retry };
}
