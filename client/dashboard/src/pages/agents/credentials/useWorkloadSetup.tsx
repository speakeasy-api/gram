import { useOrganization, useProject } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { WorkloadIssuerSelector } from "./WorkloadIssuerSelector";
import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import { AssertionReuseField } from "../WorkloadIssuerPolicy";
import { CLAUDE_TAG_KEY } from "../tokenReuse";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { ChevronRight } from "lucide-react";
import { ServiceError } from "@gram/client/models/errors/serviceerror.js";
import type { WorkloadAdmission } from "@gram/client/models/components/workloadadmission.js";
import { useAdmitWorkloadSubjectMutation } from "@gram/client/react-query/admitWorkloadSubject.js";
import { useRegisterWorkloadIssuerMutation } from "@gram/client/react-query/registerWorkloadIssuer.js";
import { useWithdrawWorkloadSubjectMutation } from "@gram/client/react-query/withdrawWorkloadSubject.js";
import {
  invalidateAllWorkloadIdentities,
  queryKeyWorkloadIdentities,
  useWorkloadIdentities,
} from "@gram/client/react-query/workloadIdentities.js";
import { invalidateAllWorkloadAgentSignIn } from "@gram/client/react-query/workloadAgentSignIn.js";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  customSetupInstructions,
  CUSTOM_PLATFORM_KEY,
} from "./CustomSetupInstructions";
import { platformSetup } from "./platformSetups";
import {
  ComputedStatus,
  RuleReach,
  ShadowingIssuers,
  type ProjectIssuer,
} from "./SetupFields";
import type {
  PlatformSetup,
  SetupAgent,
  SetupContext,
  SetupServer,
  SetupStep,
} from "./setupInstructions";
import {
  connectedIssuer,
  duplicateRuleMessage,
  existingRule,
  exactRuleLabels,
  issuerMatchCandidates,
  sameIssuer,
  type CatalogEntry,
  type VariableValues,
} from "./workloadCatalog";
import { useSetupValues, type SetupValues } from "./workloadTokenEndpoints";

/**
 * The state behind a platform's guided setup, run for the agent this wizard
 * is provisioning.
 *
 * Each of the platform's steps becomes a step of this wizard, so there is a
 * single stepper and a single Back and Continue throughout. The state lives
 * here rather than in a step because every step is a separate render, and
 * what one collects the next reads.
 */

export interface WorkloadSetup {
  exchange: SetupValues;
  /**
   * Whether the platform takes its tokens from a shared authorization server,
   * so one is chosen for it. False until the platform's setup is known, and
   * for a platform that gets its tokens its own way.
   */
  usesSharedServer: boolean;
  /** The platform's steps, each of which is a step of the wizard. */
  steps: SetupStep[];
  /**
   * What the platform demands before any of this works, shown as a disclosure
   * on its first step. Null when it demands nothing.
   */
  requirements: ReactNode | null;
  /** One step's body, with the wizard's own answers already filled in. */
  render: (step: SetupStep) => ReactNode;
  /** Whether a step has everything it asks for. */
  complete: (step: SetupStep) => boolean;
  /** Trusts the platform and admits the subject; false if either failed. */
  connect: () => Promise<boolean>;
  connecting: boolean;
  /** Whether the values collected so far make a rule that can be saved. */
  canConnect: boolean;
  /** Why connecting failed, or null. */
  error: string | null;
  /** Whether the rule on screen is one this agent already holds. */
  connected: boolean;
  /** Whether the held rule is a wildcard its issuer no longer accepts, so
   *  it is stored and admits nothing. */
  inert: boolean;
  /** Whether the rule on screen is still a wildcard where the held one is
   *  inert: the issuer would refuse it, so it cannot be saved. */
  wildcardRefused: boolean;
  /** What the reader has typed, for the summary rail to name. */
  values: Record<string, string>;
}

export function useWorkloadSetup({
  entry,
  platformKey,
  agentName,
  agent = null,
  ensureAgent,
  onConnected,
  onValueChange,
  initialValues,
  replacing,
  readOnly = false,
  setupOverride,
  targetProjectId,
  requireOneProvider = false,
  servers = [],
  reach: givenReach,
  defaultToProject = false,
  canChooseOrganization = false,
}: {
  /**
   * A new catalog rule applies to the project being browsed rather than the
   * whole organization, unless the reader opts into the organization.
   */
  defaultToProject?: boolean;
  /** The reader may opt a new catalog rule into the whole organization. */
  canChooseOrganization?: boolean;
  /** The servers the agent may call, for steps that name one to call. */
  servers?: SetupServer[];
  /**
   * Where the agent's servers are, for checking which projects' own issuers
   * override the rule. Defaults to the projects of `servers`, or every
   * project when there are none.
   */
  reach?: ServerReach;
  /** Reuses issuer registration and admission for non-MCP setup. */
  setupOverride?: PlatformSetup;
  /** An inference exchange cannot use another project’s issuer. */
  targetProjectId?: string;
  /**
   * Refuse to connect until the agent's servers share one MCP authentication
   * provider, rechecked here because the providers may finish loading after
   * the step that shows the mismatch.
   */
  requireOneProvider?: boolean;
  /** The catalog's policy for the platform, absent for a custom one. */
  entry: CatalogEntry | undefined;
  /** The chosen platform, which may be the custom one. Null until chosen. */
  platformKey: string | null;
  /** The agent the access rule will name, by the name the wizard holds. */
  agentName: string;
  /** The agent the setup is for, once it exists. */
  agent?: SetupAgent | null;
  /** Creates the agent if it does not exist yet, and returns its id. */
  ensureAgent: () => Promise<string>;
  /**
   * The platform is trusted and the rule saved, against this agent, with the
   * id of the rule this attempt saved, once every rule it replaced is gone.
   */
  onConnected: (agentID: string, savedAdmissionID?: string) => void;
  /** What the rule already says, when one is being edited rather than made. */
  initialValues?: VariableValues;
  /**
   * The rule this agent already holds, when it is being edited. Left as it
   * is, the create step has nothing to write. Changed, the create step admits
   * the new rule for the same agent and then withdraws this one: the API
   * fixes a rule's issuer and subject at admission, so a change is a
   * replacement.
   */
  replacing?: WorkloadAdmission;
  /**
   * The reader may look at the setup but not change it, such as someone
   * editing an agent without permission to manage workload identities.
   */
  readOnly?: boolean;
  /** A value was typed, so the rail can mark what just changed. */
  onValueChange?: (key: string) => void;
}): WorkloadSetup {
  const queryClient = useQueryClient();
  const organization = useOrganization();
  const project = useProject();
  const identityRequest = { gramProject: project.slug };
  const identities = useWorkloadIdentities(identityRequest, undefined, {
    throwOnError: false,
  });
  const issuers = (identities.data?.issuers ?? []).filter(
    (issuer) =>
      issuer.organizationId === organization.id &&
      (issuer.projectId === "" || issuer.projectId === project.id),
  );
  const admissions = identities.data?.admissions ?? [];

  const [values, setValues] = useState<VariableValues>(initialValues ?? {});
  // The rule and the catalog both land after the first render, so what the
  // rule already says is filled in when it arrives — once, and only while
  // the reader has typed nothing of their own.
  const adopted = useRef(false);
  useEffect(() => {
    if (adopted.current || initialValues === undefined) return;
    if (Object.keys(initialValues).length === 0) return;
    if (Object.keys(values).length > 0) return;
    adopted.current = true;
    setValues(initialValues);
  }, [initialValues, values]);
  const [connecting, setConnecting] = useState(false);
  // Set before the first await, so a second click cannot start another save
  // while the first is still checking.
  const inFlight = useRef(false);
  const [organizationWide, setOrganizationWide] = useState(false);
  const [reuseIssuer, setReuseIssuer] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  // The catalog's platforms come from the same map the picker offers tiles
  // from, plus the custom flow for everything the catalog does not know.
  const setup =
    setupOverride ??
    (platformKey === CUSTOM_PLATFORM_KEY
      ? customSetupInstructions()
      : entry === undefined
        ? undefined
        : platformSetup(entry));

  // A platform whose runtime gets its tokens its own way doesn't take them from
  // one shared provider, so its servers needn't share one.
  const setupValues = useSetupValues(
    targetProjectId,
    setup?.ownTokenExchange ? [] : servers,
  );

  // The issuer this flow has already trusted, so a retry after a later failure
  // does not try to trust it a second time. The URL rather than a flag: a
  // custom platform's issuer can still be edited afterwards, and registering
  // the new one is exactly what the retry then has to do.
  const [trustedIssuer, setTrustedIssuer] = useState<{
    key: string;
    id: string;
  } | null>(null);
  // The rule this flow saved. Once there is one it, not the prop, is what
  // the agent holds: the refetched list may name any of the agent's rules
  // first while a superseded one is still waiting to be withdrawn.
  const [saved, setSaved] = useState<HeldRule | null>(null);
  // Rules this flow superseded but has not withdrawn yet, so a retry after a
  // failed withdrawal finishes the job, and a further change does not lose
  // track of the rule it replaces.
  // Each with the project it was written in, so a retry withdraws it there.
  const [stale, setStale] = useState<{ id: string; gramProject: string }[]>([]);

  const registerIssuer = useRegisterWorkloadIssuerMutation();
  const admitSubject = useAdmitWorkloadSubjectMutation();
  const withdrawSubject = useWithdrawWorkloadSubjectMutation();
  const sdk = useSdkClient();

  const customFlow = platformKey === CUSTOM_PLATFORM_KEY;
  const selectedIssuer = issuers.find((issuer) =>
    values.issuer_id
      ? issuer.id === values.issuer_id
      : issuer.issuer === values.issuer,
  );
  const resolvedValues =
    selectedIssuer && customFlow
      ? {
          ...values,
          name: selectedIssuer.name,
          issuer: selectedIssuer.issuer,
          jwks_uri: selectedIssuer.jwksUri,
        }
      : values;
  const connection =
    customFlow &&
    (!selectedIssuer || identities.isPending || identities.isError)
      ? null
      : (setup?.connection(resolvedValues) ?? null);
  type ConnectionValues = NonNullable<typeof connection>;
  const selectIssuer = (issuer: WorkloadIssuer) => {
    setValues((current) => ({
      ...current,
      issuer_id: issuer.id,
      name: issuer.name,
      issuer: issuer.issuer,
      jwks_uri: issuer.jwksUri,
    }));
    onValueChange?.("issuer");
  };
  const platformName = entry?.displayName ?? "this platform";

  // The rule the agent holds as far as this flow knows: the one it saved,
  // or else the one being edited. The prop is read rather than seeded into
  // state because the admission arrives a render or two after the first.
  const current: HeldRule | null = saved ?? replacing ?? null;
  // The rule this flow already holds is not a clash with itself.
  const ours =
    connection !== null &&
    current !== null &&
    sameRule(connection, current) &&
    // Two issuers may share a URL; a custom rule moved to another is new.
    (!customFlow ||
      selectedIssuer === undefined ||
      current.workloadIssuerId === selectedIssuer.id);
  // Nothing to write: the values on screen are the rule the agent holds, and
  // nothing it replaced is still waiting to be withdrawn.
  const unchanged = ours && stale.length === 0;
  // The held wildcard is inert because its issuer no longer accepts them, so
  // a replacement that is still a wildcard under that same issuer would be
  // refused too. Another issuer decides for itself.
  const inert =
    current?.matchKind === "wildcard" && current.wildcardActive === false;
  const wildcardRefused =
    inert &&
    !unchanged &&
    connection?.matchKind === "wildcard" &&
    connection.issuer === current?.issuer;
  // A replacement keeps the replaced rule's tier: a rule admitted for one
  // project stays with that project rather than widening to the
  // organization, whatever tier its issuer was registered at.
  // A rule of another project is only ever a cached read from before the
  // reader moved here, so it is refused rather than written.
  const otherProjectRule =
    !!current?.projectId && current.projectId !== project.id;
  const keptProjectSlug = current?.projectId ? project.slug : undefined;
  // A new catalog rule applies to the project the setup runs in, so it
  // cannot clash with another project's own issuer. The organization tier is
  // an opt-in for those who may choose it.
  const offersProjectTier =
    !customFlow && current === null && defaultToProject && !!project.slug;
  const projectTierChosen = offersProjectTier && !organizationWide;
  const tier = customFlow
    ? {
        gramProject: keptProjectSlug ?? project.slug,
        // A replacement keeps the held rule's scope, whichever issuer is
        // picked for it.
        projectScoped:
          current !== null ? !!current.projectId : !!selectedIssuer?.projectId,
      }
    : current === null
      ? projectTierChosen
        ? { gramProject: project.slug, projectScoped: true }
        : undefined
      : keptProjectSlug !== undefined
        ? { gramProject: keptProjectSlug, projectScoped: true }
        : { projectScoped: false };
  // A catalog platform's new rule is written at the organization tier, so
  // only an organization-tier issuer counts as already trusting it there. A
  // project's own row for the same URL would skip the registration that
  // admission needs, and the admission would then find no issuer at its tier.
  // A replacement that keeps a project's tier may use that project's issuer.
  const organizationTier = !customFlow && !tier?.projectScoped;
  // A project-only rule gets the project's own issuer, never the
  // organization's: agent assignments are keyed by issuer, so a rule under a
  // shared issuer could change the agent another project's jobs resolve to.
  const tierIssuers = organizationTier
    ? issuers.filter((issuer) => issuer.projectId === "")
    : projectTierChosen
      ? issuers.filter((issuer) => issuer.projectId === project.id)
      : issuers;
  // The tier the access rule is written at, and the issuer row the server
  // admits it under: a project's own row when it has one, else the
  // organization's, which a project-only rule never shares.
  const ruleProjectId = tier?.projectScoped
    ? current?.projectId || project.id
    : "";
  // The rows an assertion carrying the platform's iss resolves to: the
  // server compares each stored URL as written with the spellings of that
  // iss, and a project's own rows take precedence over the organization's.
  const reachableFrom = (rows: WorkloadIssuer[]) =>
    connection === null
      ? []
      : rows.filter((issuer) =>
          issuerMatchCandidates(connection.issuer).includes(issuer.issuer),
        );
  const atTier = (projectId: string) =>
    issuers.filter((issuer) => issuer.projectId === projectId);
  const organizationReachable = reachableFrom(atTier(""));
  const organizationIssuer = organizationReachable[0];
  const ruleTierRows = ruleProjectId === "" ? [] : atTier(ruleProjectId);
  const ruleTierReachable = reachableFrom(ruleTierRows);
  // Every row that would answer for the catalog rule at its tier.
  const reachable =
    ruleProjectId === ""
      ? organizationReachable
      : ruleTierReachable.length > 0 || projectTierChosen
        ? ruleTierReachable
        : organizationReachable;
  // More than one: the server refuses the rule as ambiguous.
  const ambiguousIssuers = !customFlow && reachable.length > 1 ? reachable : [];
  const targetIssuer =
    connection === null
      ? undefined
      : customFlow
        ? selectedIssuer
        : reachable.length === 1
          ? reachable[0]
          : undefined;
  // A trusted issuer whose stored URL the platform's tokens do not resolve
  // to: a rule saved under it would never be used, and registering another
  // beside it would clash on its name.
  // Lookup also reaches a row stored with a trailing slash or default port,
  // but verification compares the token's iss with the stored URL exactly,
  // so such a row is no more usable than one lookup misses.
  const unreachableIssuer =
    customFlow || connection === null
      ? undefined
      : reachable.length === 0
        ? (ruleProjectId === "" ? atTier("") : ruleTierRows).find((issuer) =>
            sameIssuer(issuer.issuer, connection.issuer),
          )
        : reachable.length === 1 &&
            reachable[0]?.issuer !== connection.issuer.trim()
          ? reachable[0]
          : undefined;
  // A custom replacement keeps its scope, so the picked issuer must be one
  // the rule can be bound to there: an organization-wide rule cannot use a
  // project's issuer, and a project rule under the organization's issuer is
  // resolved by URL, which a project row reaching the same tokens would win.
  const incompatibleIssuer =
    customFlow && current !== null && selectedIssuer !== undefined
      ? !current.projectId
        ? selectedIssuer.projectId !== ""
          ? "This rule applies to every project, so it needs an organization issuer."
          : null
        : selectedIssuer.projectId === "" &&
            atTier(current.projectId).some(
              (issuer) =>
                issuer.id !== selectedIssuer.id &&
                issuerMatchCandidates(selectedIssuer.issuer).includes(
                  issuer.issuer,
                ),
            )
          ? `This project has its own issuer for ${selectedIssuer.issuer}, which takes precedence over ${selectedIssuer.name}. Choose that one instead.`
          : null
      : null;
  // The issuer the rule is bound to by id, an inherited organization issuer
  // included, so the server refuses rather than resolve the URL to a row
  // registered since.
  const expectedIssuerId = targetIssuer?.id;
  // Where an issuer this flow registers goes: the tier the catalog rule is
  // written at, which an edit keeps, so a project rule gets its project's own.
  const registerProject =
    !customFlow && tier?.projectScoped && tier.gramProject
      ? {
          slug: tier.gramProject,
          id: ruleProjectId,
          name: project.name || project.slug,
        }
      : null;
  // Registering the project's own issuer takes precedence over the
  // organization's in this project, so its organization-wide rules stop
  // applying here, and so do the project's rules that use the organization's.
  const overridesOrganization =
    projectTierChosen &&
    targetIssuer === undefined &&
    organizationIssuer !== undefined;
  const orphanedRules = overridesOrganization
    ? admissions.filter(
        (admission) =>
          admission.workloadIssuerId === organizationIssuer?.id &&
          admission.projectId === project.id,
      )
    : [];
  // Trust is recorded per tier, so switching tiers after a failed save still
  // registers the issuer where the new tier needs it.
  const trustKey =
    connection === null
      ? null
      : `${organizationTier ? "" : (tier?.gramProject ?? project.slug)}\n${connection.issuer}`;
  const isTrusted =
    connection !== null &&
    (trustKey === trustedIssuer?.key ||
      (customFlow
        ? connectedIssuer(connection.issuer, tierIssuers) !== undefined
        : targetIssuer !== undefined));
  // Token reuse is chosen here only when this setup registers a new issuer.
  // An issuer that is already trusted is changed from the agent's Federated
  // access row, which knows exactly which issuer it is. Claude Tag's tokens
  // are never sent twice, so registering it offers no reuse.
  const offersReuse =
    !isTrusted &&
    platformKey !== CLAUDE_TAG_KEY &&
    entry?.key !== CLAUDE_TAG_KEY;
  // Whether this setup overrides inherited trust, or must register at all,
  // is only known once the project's policy is read: registering on an
  // unread one could add a project issuer beside one the organization
  // already trusts, cutting off the project's other jobs.
  const projectPolicyUnknown =
    (projectTierChosen || (!isTrusted && registerProject !== null)) &&
    (identities.data === undefined || identities.isError);
  // A project that trusts the same issuer on its own takes precedence in that
  // project: its MCP servers match a token against the project's rules, not
  // the organization-tier one this flow saves, so a job reaches them as a
  // different identity or not at all. The rule is organization-wide, so it
  // matters in every project that holds a server the agent calls, not only
  // this one; a project the agent calls nothing in is not affected, and
  // warning about it sends the operator after an issuer they need not touch.
  // Without a reach from the caller, the projects of the servers it named
  // stand in, or every project when it named none.
  // Keyed on the ids, not the array, which the caller rebuilds every render.
  const serverProjects = servers.flatMap((server) =>
    server.projectId ? [server.projectId] : [],
  );
  const reach: ServerReach =
    givenReach ??
    (serverProjects.length > 0
      ? { kind: "projects", projectIds: serverProjects }
      : { kind: "everywhere" });
  // Null checks every project; a set checks those only.
  // An unknown reach still checks the projects known without the servers.
  const knownProjects =
    reach.kind === "projects"
      ? reach.projectIds
      : reach.kind === "unknown"
        ? (reach.known ?? [])
        : [];
  const reachKey =
    reach.kind === "projects" ||
    (reach.kind === "unknown" && knownProjects.length > 0)
      ? `projects:${[...new Set(knownProjects.filter((id) => id !== ""))].sort().join(",")}`
      : reach.kind;
  const checkedProjects = useMemo(() => {
    if (!reachKey.startsWith("projects:")) return null;
    const ids = reachKey.slice("projects:".length);
    return new Set(ids === "" ? [] : ids.split(","));
  }, [reachKey]);
  const { shadows, unchecked, settle } = useProjectIssuers(
    organizationTier && connection !== null && reachKey !== "unknown"
      ? connection.issuer
      : null,
    checkedProjects,
  );
  // The agent's servers could not be read, so the projects they are in were
  // not checked: say so rather than let the silence read as "nothing
  // overrides this rule".
  const reachFailed =
    organizationTier &&
    connection !== null &&
    reach.kind === "unknown" &&
    reach.failed;
  // A rule under an issuer not yet registered cannot be a duplicate.
  const conflicting =
    connection === null || ours || targetIssuer === undefined
      ? undefined
      : existingRule(targetIssuer.id, admissions, connection, ruleProjectId);
  const ruleConflict =
    conflicting === undefined
      ? null
      : duplicateRuleMessage(entry, platformName, conflicting.agentName);

  /**
   * Create the agent, trust the platform, and admit the subject against it.
   * The agent comes first because the access rule names it: a rule saved
   * without one is refused at the token endpoint. When a rule is being
   * replaced, the old one is withdrawn only after the new one is saved, so
   * the agent is never left without one.
   */
  const connect = async (): Promise<boolean> => {
    if (connection === null || readOnly || inFlight.current) return false;
    if (unchanged) return true;
    // The scope and Connect stay locked from here, through the organization
    // preflight, until the attempt ends.
    inFlight.current = true;
    setConnecting(true);
    try {
      return await attemptConnect(connection);
    } finally {
      inFlight.current = false;
      setConnecting(false);
    }
  };

  const attemptConnect = async (
    connection: ConnectionValues,
  ): Promise<boolean> => {
    if (otherProjectRule) {
      setError(
        "This access rule belongs to another project. Open that project to change it.",
      );
      return false;
    }
    if (
      requireOneProvider &&
      (setupValues.checking || setupValues.mismatch !== null)
    ) {
      setError(
        setupValues.checking
          ? "Still checking which shared authorization server this agent's servers use. Try again in a moment."
          : "Some of this agent's servers aren't on the shared authorization server chosen for it. Go back to Agent sign-in to fix it.",
      );
      return false;
    }
    // A clash the list already shows is refused by the server anyway, and
    // going ahead would create the agent first and strand it behind a failure
    // the step had been naming all along.
    if (ruleConflict !== null) {
      setError(ruleConflict);
      return false;
    }
    // An organization-wide rule waits for the projects that override it to
    // be read; if that turns up anything new, stop so it can be read first.
    if (organizationTier && (await settle())) return false;
    // An issuer that only takes exact rules refuses a wildcard; say so
    // before the agent is created rather than after.
    if (
      connection.matchKind === "wildcard" &&
      targetIssuer?.allowWildcardAdmission === false
    ) {
      const choices = customFlow
        ? ["This subject only"]
        : entry
          ? exactRuleLabels(entry)
          : [];
      setError(
        choices.length > 0
          ? `${targetIssuer.name} only accepts exact rules. Choose ${quotedChoices(choices)} instead.`
          : `${platformName} needs an issuer that accepts wildcard rules, and ${targetIssuer.name} only accepts exact rules. Ask an organization admin to allow wildcard rules on it.`,
      );
      return false;
    }
    if (incompatibleIssuer !== null) {
      setError(incompatibleIssuer);
      return false;
    }
    if (ambiguousIssuers.length > 0) {
      setError(
        `${ambiguousIssuers.map((issuer) => issuer.name).join(" and ")} both accept ${platformName} tokens here, so a rule cannot be bound to one of them. Withdraw the duplicate setup first.`,
      );
      return false;
    }
    if (unreachableIssuer !== undefined) {
      setError(
        `${unreachableIssuer.name} is saved as ${unreachableIssuer.issuer}, but ${platformName} tokens carry ${connection.issuer}, so a rule under it would never match. Withdraw that setup and connect again.`,
      );
      return false;
    }
    if (projectPolicyUnknown) {
      setError(
        identities.isError
          ? `Could not check ${project.name || project.slug}'s ${platformName} setup. Try again.`
          : `Still checking ${project.name || project.slug}'s ${platformName} setup. Try again in a moment.`,
      );
      void identities.refetch();
      return false;
    }
    setError(null);
    // Registering the issuer conflicts on a duplicate name, admitting the rule
    // on a duplicate rule; only the second means the values are taken.
    let admitting = false;
    let withdrawing = false;
    // The verified rule this attempt saved, if it saved one.
    let savedAdmissionID: string | undefined;
    // The save could not be confirmed to bind the issuer it was meant to.
    let unverified = false;
    let pending = stale;
    // A project issuer this attempt registered, withdrawn again if its first
    // rule is refused: alone it would only override the organization's.
    let registered: string | null = null;
    // The issuer the access rule is bound to, by id.
    let bindTo =
      expectedIssuerId ??
      (trustKey !== null && trustedIssuer?.key === trustKey
        ? trustedIssuer.id
        : undefined);
    try {
      const agentID = await ensureAgent();
      if (!isTrusted) {
        const trusted = await registerIssuer.mutateAsync({
          request: {
            // A project-tier rule is trusted by that project alone.
            ...(registerProject ? { gramProject: registerProject.slug } : {}),
            registerWorkloadIssuerForm: {
              ...(registerProject ? { projectScoped: true } : {}),
              name: connection.name,
              description: connection.description,
              issuer: connection.issuer,
              jwksUri: connection.jwksUri,
              allowAssertionReuse:
                offersReuse && reuseIssuer === connection.issuer,
              tags: [],
            },
          },
        });
        // A server that predates issuer_id leaves it out; names are unique
        // within a tier, so the row by name and URL is the one registered.
        const registeredTier = registerProject?.id ?? "";
        bindTo =
          trusted?.issuerId ??
          (trusted?.issuers ?? []).find(
            (issuer) =>
              issuer.projectId === registeredTier &&
              issuer.name === connection.name &&
              issuer.issuer === connection.issuer,
          )?.id;
        if (trustKey !== null && bindTo !== undefined) {
          setTrustedIssuer({ key: trustKey, id: bindTo });
        }
        if (registerProject) {
          registered = bindTo ?? null;
          void queryClient.invalidateQueries({
            queryKey: projectIssuersKey(organization.id, registerProject.id),
          });
        }
      }
      if (!ours) {
        // A project-only rule is written only when pinned to the project's
        // own issuer: by URL it could fall to the organization's, whose
        // agent assignment other projects' jobs share.
        if (registerProject && bindTo === undefined) {
          unverified = true;
          throw new Error("no issuer to pin the project rule to");
        }
        admitting = true;
        const policy = await admitSubject.mutateAsync({
          request: {
            ...(tier?.gramProject ? { gramProject: tier.gramProject } : {}),
            admitWorkloadSubjectForm: {
              ...(tier ? { projectScoped: tier.projectScoped } : {}),
              issuer: connection.issuer,
              ...(bindTo !== undefined ? { issuerId: bindTo } : {}),
              subject: connection.subject,
              matchKind: connection.matchKind,
              agentId: agentID,
              // A replacement keeps the label and tags the old rule carried.
              ...(current?.name ? { name: current.name } : {}),
              tags: current?.tags ?? [],
            },
          },
        });
        admitting = false;
        // By the id the save returned, as an equivalent rule under another
        // issuer may be listed beside it; from a server that predates the
        // id, the rule under the issuer it was bound to.
        const created = policy?.admissions?.find((admission) =>
          policy.admissionId !== undefined
            ? admission.id === policy.admissionId
            : admission.agentId === agentID &&
              admission.projectId === ruleProjectId &&
              (bindTo === undefined || admission.workloadIssuerId === bindTo) &&
              sameRule(connection, admission),
        );
        // A server that ignores the pin, or bound the rule elsewhere, saved
        // a rule this flow cannot vouch for: keep the old one and stop.
        const expectedBinding = bindTo ?? expectedIssuerId;
        const boundIssuerId =
          policy?.workloadIssuerId ?? created?.workloadIssuerId;
        if (
          (bindTo !== undefined && policy?.admissionId === undefined) ||
          (expectedBinding !== undefined &&
            boundIssuerId !== undefined &&
            boundIssuerId !== expectedBinding)
        ) {
          unverified = true;
          throw new Error("admission binding not confirmed");
        }
        // The rule the new one supersedes, withdrawn below. Its id comes from
        // the prop or from the policy the last save returned.
        if (current?.id) {
          pending = [...pending, { id: current.id, gramProject: project.slug }];
        }
        setStale(pending);
        savedAdmissionID = created?.id ?? policy?.admissionId;
        setSaved(
          created ?? {
            id: policy?.admissionId ?? "",
            workloadIssuerId: policy?.workloadIssuerId ?? bindTo ?? "",
            issuer: connection.issuer,
            subject: connection.subject,
            matchKind: connection.matchKind,
            name: current?.name ?? "",
            tags: current?.tags ?? [],
            // The rule's tier even when the response did not list it, so a
            // later change replaces it at that tier rather than widening it.
            projectId: ruleProjectId,
          },
        );
      }
      for (const rule of pending) {
        withdrawing = true;
        await withdrawSubject.mutateAsync({
          request: { id: rule.id, gramProject: rule.gramProject },
        });
        pending = pending.filter((other) => other.id !== rule.id);
        setStale(pending);
      }
      // A retry that only finished withdrawing reports the rule an earlier
      // attempt saved, so the caller follows it all the same.
      onConnected(agentID, (savedAdmissionID ?? saved?.id) || undefined);
      return true;
    } catch (failure) {
      let message = unverified
        ? `Speakeasy could not confirm this rule is bound to ${targetIssuer?.name ?? `the ${platformName} setup it was meant for`}${current !== null ? ", so the rule it replaces was kept" : ""}. Check this agent's access rules, then try again.`
        : withdrawing
          ? "The new access rule was saved, but the old one could not be removed. Try again."
          : connectFailureMessage(entry, platformName, failure, admitting);
      if (admitting && registered !== null && registerProject) {
        setTrustedIssuer(null);
        try {
          await sdk.workloadIdentities.withdrawIssuer({
            id: registered,
            gramProject: registerProject.slug,
            checkExpectedRules: true,
            expectedRules: [],
          });
        } catch {
          message += ` The ${platformName} setup it added to ${registerProject.name} could not be removed, so organization-wide rules no longer apply there. Withdraw it from the project's workload identities.`;
        }
        void queryClient.invalidateQueries({
          queryKey: projectIssuersKey(organization.id, registerProject.id),
        });
      }
      setError(message);
      return false;
    } finally {
      // Refetched on failure too: the platform may have been trusted before
      // the access rule was refused, and a retry must then only add the rule.
      await Promise.all([
        invalidateAllWorkloadIdentities(queryClient, { refetchType: "all" }),
        invalidateAllWorkloadAgentSignIn(queryClient, { refetchType: "all" }),
      ]);
    }
  };

  const context: SetupContext = {
    values: resolvedValues,
    setValue: (key: string, value: string) => {
      setValues((current) => ({ ...current, [key]: value }));
      onValueChange?.(key);
    },
    agentName,
    agent,
    // The rule this wizard saved, or the one it opened with: what a step
    // that checks the setup matches Claude's sign-ins against.
    heldRule: current,
    computed: setupValues.values ?? {},
    servers,
    // Folded away when it has nothing to say, which is almost always. When it
    // does, the values above it are blank and this is the reason, so it is
    // shown where that can be read rather than behind a disclosure.
    issuerPicker:
      setupValues.unavailableReason !== null ? (
        <ComputedStatus setupValues={setupValues} />
      ) : (
        <details className="pt-2">
          <summary className="text-muted-foreground hover:text-foreground cursor-pointer text-sm">
            Advanced
          </summary>
          <div className="bg-muted/40 border-muted-foreground/30 mt-2 border p-4">
            <ComputedStatus setupValues={setupValues} />
          </div>
        </details>
      ),
    ruleConflict,
  };

  return {
    exchange: setupValues,
    usesSharedServer: setup !== undefined && setup.ownTokenExchange !== true,
    steps: setup?.steps ?? [],
    requirements: setup?.requirements ?? null,
    // A disabled fieldset disables every control inside it, the catalog's
    // fields and the issuer picker alike, so a read-only reader cannot type
    // a change that Continue would then drop, and nobody can change the rule
    // a pending save is writing.
    render: (step) => (
      <fieldset
        disabled={readOnly || connecting}
        className="m-0 min-w-0 border-0 p-0"
      >
        {customFlow && step.id === "issuer" ? (
          <WorkloadIssuerSelector
            key={`${organization.id}:${project.id}`}
            issuers={issuers}
            selectedId={selectedIssuer?.id ?? ""}
            loading={identities.isPending}
            failed={identities.isError}
            onRetry={() => {
              void identities.refetch();
            }}
            onSelect={selectIssuer}
            issuerStep={step}
            onCreated={(policy, issuer) => {
              queryClient.setQueryData(
                queryKeyWorkloadIdentities(identityRequest),
                policy,
              );
              selectIssuer(issuer);
              // An organization-tier create response may omit project-tier rows.
              if (!issuer.projectId) {
                void queryClient.invalidateQueries({
                  queryKey: queryKeyWorkloadIdentities(identityRequest),
                });
              }
            }}
          />
        ) : (
          <div className="space-y-4">
            {step.body(context)}
            {step.phase === "create" && offersProjectTier && (
              <RuleReach
                projectName={project.name || project.slug}
                organizationName={organization.name}
                platformName={platformName}
                organizationWide={organizationWide}
                canChooseOrganization={canChooseOrganization}
                disabled={connecting}
                onChange={setOrganizationWide}
              />
            )}
            {step.phase === "create" && overridesOrganization && (
              <div className="text-muted-foreground space-y-1 text-sm">
                <p>
                  {project.name || project.slug} will get its own {platformName}{" "}
                  setup. Organization-wide {platformName} rules will stop
                  applying to its MCP servers.
                </p>
                {orphanedRules.length > 0 && (
                  <>
                    <p>
                      {orphanedRules.length === 1
                        ? "This rule"
                        : `These ${orphanedRules.length} rules`}{" "}
                      in {project.name || project.slug} use the
                      organization&apos;s setup and will stop working too:
                    </p>
                    <ul className="list-disc pl-5">
                      {orphanedRules.map((rule) => (
                        <li key={rule.id}>{rule.subject}</li>
                      ))}
                    </ul>
                  </>
                )}
              </div>
            )}
            {step.phase === "create" && shadows.length > 0 && (
              <ShadowingIssuers
                shadows={shadows}
                platformName={platformName}
                onWithdrawn={(projectId, policy) => {
                  queryClient.setQueryData(
                    projectIssuersKey(organization.id, projectId),
                    policy,
                  );
                  void queryClient.invalidateQueries({
                    queryKey: projectIssuersKey(organization.id, projectId),
                  });
                  void invalidateAllWorkloadIdentities(queryClient);
                  void invalidateAllWorkloadAgentSignIn(queryClient);
                }}
              />
            )}
            {step.phase === "create" && reachFailed && (
              <p className="text-muted-foreground text-sm">
                Speakeasy could not read this agent&apos;s servers, so it could
                not check whether a project they are in also trusts{" "}
                {platformName} on its own.
              </p>
            )}
            {step.phase === "create" && unchecked.length > 0 && (
              <p className="text-muted-foreground text-sm">
                Speakeasy could not check whether{" "}
                {unchecked.map((project) => project.name).join(", ")}{" "}
                {unchecked.length === 1 ? "has its" : "have their"} own{" "}
                {platformName} setup. Projects you can&apos;t open weren&apos;t
                checked either.
              </p>
            )}
            {step.phase === "create" && offersReuse && (
              <Collapsible>
                <CollapsibleTrigger className="text-muted-foreground hover:text-foreground flex items-center gap-1 text-sm [&[data-state=open]>svg]:rotate-90">
                  <ChevronRight
                    aria-hidden="true"
                    className="size-3.5 transition-transform"
                  />
                  Advanced
                </CollapsibleTrigger>
                <CollapsibleContent className="mt-3">
                  <AssertionReuseField
                    checked={
                      connection !== null && reuseIssuer === connection.issuer
                    }
                    disabled={connecting || connection === null}
                    onChange={(checked) =>
                      setReuseIssuer(
                        checked ? (connection?.issuer ?? null) : null,
                      )
                    }
                  />
                </CollapsibleContent>
              </Collapsible>
            )}
          </div>
        )}
      </fieldset>
    ),
    complete: (step) =>
      customFlow && step.id === "issuer"
        ? !!selectedIssuer && !identities.isPending && !identities.isError
        : (step.complete?.(context) ?? true),
    connect,
    connecting,
    canConnect: connection !== null && !wildcardRefused,
    connected: unchanged,
    // The held rule, not the form: a reader cannot save, and the form may
    // not read a saved rule back exactly. A newly saved rule has no
    // wildcardActive, since the issuer accepted it.
    inert,
    wildcardRefused,
    error,
    values,
  };
}

function projectIssuersKey(organizationId: string, projectId: string) {
  return ["workload-setup-project-issuers", organizationId, projectId];
}

/** How long one project's issuers, read for the warning, are reused. */
const PROJECT_ISSUERS_STALE_TIME_MS = 60_000;

/**
 * Every project that trusts this issuer URL on its own, with that issuer,
 * among `only` when given (the projects holding the agent's servers).
 * Workload identities are listed per project, so each project the reader can
 * open is read once there is an issuer to look for; one that cannot be read
 * is reported as unchecked rather than taken as trusting nothing. Projects
 * the reader cannot open are not listed to them, so they are never checked.
 *
 * The reads are keyed apart from the policy lists the setup invalidates after
 * every save: a save never writes another project's issuers, so refetching
 * every project then would only make Connect wait.
 */
function useProjectIssuers(
  issuer: string | null,
  only: ReadonlySet<string> | null,
): {
  shadows: ProjectIssuer[];
  unchecked: { name: string }[];
  /**
   * Waits for any first reads still running; true when they found a project
   * the warning had not shown yet.
   */
  settle: () => Promise<boolean>;
} {
  const organization = useOrganization();
  const sdk = useSdkClient();
  const projects = (organization.projects ?? []).filter(
    (project) => project.slug && (only === null || only.has(project.id)),
  );
  const queryClient = useQueryClient();
  const read = (project: (typeof projects)[number]) => ({
    queryKey: projectIssuersKey(organization.id, project.id),
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      sdk.workloadIdentities.list({ gramProject: project.slug }, undefined, {
        signal,
      }),
  });
  const reads = useQueries({
    queries: projects.map((project) => ({
      ...read(project),
      enabled: issuer !== null,
      retry: false,
      throwOnError: false,
      staleTime: PROJECT_ISSUERS_STALE_TIME_MS,
      // One read per project; returning to the tab is no reason to repeat it.
      refetchOnWindowFocus: false,
    })),
  });
  if (issuer === null) {
    return { shadows: [], unchecked: [], settle: async () => false };
  }
  // Only a row the platform's tokens resolve to shadows it: the stored URL
  // is compared as written, never folded.
  const reachable = issuerMatchCandidates(issuer);
  const shadows = projects.flatMap((project, index) => {
    const policy = reads[index]?.data;
    return (policy?.issuers ?? [])
      .filter(
        (row) =>
          row.organizationId === organization.id &&
          row.projectId === project.id &&
          reachable.includes(row.issuer),
      )
      .map((row) => ({
        project,
        issuer: row,
        rules: (policy?.admissions ?? []).filter(
          (admission) => admission.workloadIssuerId === row.id,
        ),
      }));
  });
  const unchecked = projects.filter((_, index) => reads[index]?.isError);
  const settle = async () => {
    const pending = projects.filter((_, index) => reads[index]?.isPending);
    const settled = await Promise.allSettled(
      pending.map((project) =>
        queryClient.fetchQuery({
          ...read(project),
          retry: false,
          staleTime: PROJECT_ISSUERS_STALE_TIME_MS,
        }),
      ),
    );
    return settled.some(
      (result, index) =>
        result.status === "rejected" ||
        result.value.issuers.some(
          (row) =>
            row.organizationId === organization.id &&
            row.projectId === pending[index]?.id &&
            reachable.includes(row.issuer),
        ),
    );
  };
  return { shadows, unchecked, settle };
}

/**
 * What to tell the operator when connecting fails. A conflict while admitting
 * the rule means it was added since the list loaded, for instance in another
 * tab.
 */
/** `"A", "B" or "C"`. */
function quotedChoices(choices: string[]): string {
  const quoted = choices.map((choice) => `"${choice}"`);
  return quoted.length < 2
    ? quoted.join("")
    : `${quoted.slice(0, -1).join(", ")} or ${quoted[quoted.length - 1]}`;
}

function connectFailureMessage(
  entry: CatalogEntry | undefined,
  platformName: string,
  error: unknown,
  admitting: boolean,
): string {
  if (admitting && error instanceof ServiceError && error.statusCode === 409) {
    return duplicateRuleMessage(entry, platformName);
  }
  return error instanceof Error
    ? error.message
    : `Failed to set up ${platformName}`;
}

/**
 * Where an agent's servers are. Unknown while they are being read (or when
 * reading them failed), which is not the same as none: an unknown reach checks
 * only the `known` projects, which do not depend on the servers, where none
 * would be taken for no restriction. "everywhere" is an organization-wide All
 * servers grant.
 */
export type ServerReach =
  | { kind: "unknown"; failed: boolean; known?: string[] }
  | { kind: "everywhere" }
  | { kind: "projects"; projectIds: string[] };

/** The parts of an access rule this flow compares and carries over. */
type HeldRule = Pick<
  WorkloadAdmission,
  | "id"
  | "issuer"
  | "subject"
  | "name"
  | "tags"
  | "projectId"
  | "workloadIssuerId"
> & { matchKind: string; wildcardActive?: boolean };

/** Whether two rules admit the same subject under the same issuer. */
function sameRule(
  a: { issuer: string; subject: string; matchKind: string },
  b: { issuer: string; subject: string; matchKind: string },
): boolean {
  return (
    sameIssuer(a.issuer, b.issuer) &&
    a.subject === b.subject &&
    a.matchKind === b.matchKind
  );
}
