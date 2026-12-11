import {
  AssertionReuseBadge,
  WorkloadIssuerPolicyDialog,
} from "./WorkloadIssuerPolicy";
import { isManagedRuntimeIssuer, tokenReuseControl } from "./tokenReuse";
import { MoreActions } from "@/components/ui/MoreActions";
import { useProject } from "@/contexts/Auth";
import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import { Dialog } from "@/components/ui/Dialog";
import { enumPresentation } from "@/lib/enum";
import {
  IdentityPanel,
  IdentityPanelEmpty,
  IdentityPanelRow,
} from "@/pages/identities/IdentityPanel";
import type { ManagedAgent } from "@gram/client/models/components/managedagent.js";
import type { WorkloadAdmission } from "@gram/client/models/components/workloadadmission.js";
import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import { invalidateAllWorkloadAgentSignIn } from "@gram/client/react-query/workloadAgentSignIn.js";
import { invalidateAllWorkloadIdentities } from "@gram/client/react-query/workloadIdentities.js";
import { useWithdrawWorkloadSubjectMutation } from "@gram/client/react-query/withdrawWorkloadSubject.js";
import { useQueryClient } from "@tanstack/react-query";
import { useAgentAdmissions } from "./agentAdmissions";
import { GitHubRepositoryScopeWarning } from "./credentials/GitHubRepositoryScopeWarning";
import { matchesAllGitHubRepositories } from "./credentials/githubRepositoryScope";
import { useState } from "react";
import { Link } from "react-router";
import { toast } from "sonner";
import { useRoutes } from "@/routes";
import {
  GITHUB_ACTIONS_KEY,
  ruleCoverage as githubRuleCoverage,
} from "./credentials/githubActions";
import {
  type CatalogEntry,
  catalogEntryForIssuer,
  isTemplateWildcard,
  useCatalogEntries,
  subjectRule,
  valuesFromSubject,
} from "./credentials/workloadCatalog";

/**
 * What a rule admits, in words. A GitHub Actions rule is read back through
 * its catalog entry, since its wildcard covers one repository, not the
 * organization. Where the rule cannot be read that way (the catalog is still
 * loading or failed, or the rule matches no template) the label stays
 * neutral rather than claim the whole organization, as it does for an issuer
 * the catalog does not list. Only a rule from another catalog entry, such as
 * Claude Tag's, whose wildcard does cover the connected organization, says
 * so.
 */
function ruleCoverage(
  catalog: { entries: CatalogEntry[]; isPending: boolean; isError: boolean },
  admission: WorkloadAdmission,
): string {
  // An issuer that stopped accepting wildcard rules leaves this one stored
  // and matching nothing, whatever it would otherwise cover.
  if (admission.matchKind === "wildcard" && !admission.wildcardActive) {
    return "Admits nothing: Speakeasy no longer accepts wildcard rules from this issuer";
  }
  const entry = catalogEntryForIssuer(catalog.entries, admission.issuer);
  // Only a catalog entry establishes a wildcard's scope, and only for the
  // whole-subject wildcard its setup makes: an issuer the catalog does not
  // list, or a narrower prefix saved under one it does, may admit only a
  // slice of the organization.
  const known =
    !catalog.isPending &&
    !catalog.isError &&
    entry !== undefined &&
    entry.key !== GITHUB_ACTIONS_KEY &&
    isTemplateWildcard(entry, admission);
  if (entry?.key === GITHUB_ACTIONS_KEY) {
    const values = valuesFromSubject(entry, admission);
    // Reading a rule back can normalize it, for example trimming the owner.
    // The label describes the rule only when its values rebuild it exactly.
    const rebuilt = subjectRule(entry, values);
    const coverage =
      rebuilt?.subject === admission.subject &&
      rebuilt.matchKind === admission.matchKind
        ? githubRuleCoverage(values)
        : null;
    if (coverage !== null) return coverage;
  }
  return enumPresentation(
    {
      wildcard: known
        ? "Any workload in the connected organization"
        : "Any workload this rule matches",
      exact: "One workload",
    },
    admission.matchKind,
    "Unknown workload coverage",
  );
}

/**
 * The platforms whose own tokens this agent accepts, and the way back out.
 *
 * An admission names an agent, so the list is this agent's by filtering on
 * that id rather than by asking the server for a slice it does not offer.
 */
export function AgentFederatedAccess({
  agent,
}: {
  agent: ManagedAgent;
}): JSX.Element {
  const queryClient = useQueryClient();
  const routes = useRoutes();
  const identities = useAgentAdmissions(agent.id);
  const [removing, setRemoving] = useState<WorkloadAdmission | null>(null);
  // The issuer whose token reuse is being edited, by id, so a refreshed list
  // still opens the issuer that was clicked.
  const [editingReuse, setEditingReuse] = useState<string | null>(null);
  // The project the admissions were read from; an update is sent there too.
  const project = useProject();

  const withdraw = useWithdrawWorkloadSubjectMutation({
    onSuccess: async () => {
      await Promise.all([
        invalidateAllWorkloadIdentities(queryClient, { refetchType: "all" }),
        invalidateAllWorkloadAgentSignIn(queryClient, { refetchType: "all" }),
      ]);
      setRemoving(null);
      toast.success("Access removed");
    },
    onError: (error) => {
      toast.error(
        error instanceof Error ? error.message : "Could not remove the access",
      );
    },
  });

  const mine = identities.admissions;
  const rows = federatedAccessRows(mine, identities.issuers);
  // Only read when a rule needs it: the catalog says how to read a rule back.
  const catalog = useCatalogEntries(mine.length > 0);
  const reuseIssuer = identities.issuers.find(
    (issuer) => issuer.id === editingReuse,
  );
  const reuseControl = reuseIssuer
    ? tokenReuseControl(reuseIssuer, catalog)
    : "none";
  const githubWideRules = new Set(
    mine
      .filter(
        (rule) =>
          rule.wildcardActive &&
          matchesAllGitHubRepositories(
            rule.issuer,
            rule.subject,
            rule.matchKind,
          ),
      )
      .map((rule) => rule.id),
  );

  return (
    <>
      <IdentityPanel
        title="Federated access"
        loading={identities.isPending}
        error={identities.isError}
        onRetry={identities.refetch}
        loadingRows={1}
        footer={mine.length === 0 ? undefined : federatedAccessFooter(rows)}
      >
        {githubWideRules.size > 0 && (
          <div className="px-4 py-3">
            <GitHubRepositoryScopeWarning />
          </div>
        )}
        {mine.length === 0 ? (
          <IdentityPanelEmpty>
            No platform signs in as this agent. A platform that already mints
            tokens for its workloads can sign in as it, with no key to mint or
            store.
          </IdentityPanelEmpty>
        ) : (
          rows.map((row) =>
            row.kind === "runtime" ? (
              <IdentityPanelRow
                key={row.issuer.id}
                title="Assistant runtime"
                // Each running sandbox gets its own sign-in when it starts and
                // loses it when it stops, so they are counted, not listed.
                detail={`${row.count} running ${row.count === 1 ? "sandbox" : "sandboxes"}`}
              />
            ) : (
              <IdentityPanelRow
                key={row.admission.id}
                title={row.admission.issuerName || row.admission.issuer}
                // The subject is how Speakeasy recognises the platform's tokens.
                // Nobody reading this page has to know it, so the row says what
                // the rule covers instead of printing it.
                detail={
                  githubWideRules.has(row.admission.id)
                    ? "Matches any GitHub repository"
                    : ruleCoverage(catalog, row.admission)
                }
                // The qualifiers that tell two rules apart come last, so a
                // long repository or branch name must not cut them off.
                wrapDetail
                // A wildcard rule the platform has not enabled admits nothing.
                // That is indistinguishable from working until a sign-in fails.
                accent={
                  githubWideRules.has(row.admission.id) ||
                  (row.admission.matchKind === "wildcard" &&
                    !row.admission.wildcardActive)
                    ? "warning"
                    : undefined
                }
                trailing={
                  <div className="flex items-center gap-2">
                    {/* Single-use is the default, so the row only flags the
                        exception. */}
                    <AssertionReuseBadge issuer={row.issuer} />
                    {/* The setup flow's Agent sign-in step, which reads the
                        rule back and replaces it when it changes. */}
                    {agent.permissions.write && (
                      <Button asChild variant="secondary" size="sm">
                        <Link
                          to={`${routes.identities.agents.edit.href(agent.id)}?step=3`}
                          aria-label={`Change ${row.admission.issuerName || row.admission.issuer} access`}
                        >
                          Change
                        </Link>
                      </Button>
                    )}
                    <RequireScope scope="workload:write" level="component">
                      <Button
                        variant="destructive-secondary"
                        size="sm"
                        disabled={withdraw.isPending}
                        aria-label={`Remove ${row.admission.issuerName || row.admission.issuer} access`}
                        onClick={() => setRemoving(row.admission)}
                      >
                        <Button.Text>Remove</Button.Text>
                      </Button>
                    </RequireScope>
                    {row.issuer &&
                      tokenReuseControl(row.issuer, catalog) !== "none" && (
                        // Keyed by this row's issuer and gated on workload
                        // access alone: Change edits one of the agent's
                        // rules and needs agent write, so it cannot stand in.
                        <RequireScope scope="workload:write" level="component">
                          <MoreActions
                            triggerAriaLabel={`More actions for ${row.admission.issuerName || row.admission.issuer}`}
                            actions={[
                              {
                                label: "Token reuse…",
                                onClick: () =>
                                  setEditingReuse(row.issuer?.id ?? null),
                              },
                            ]}
                          />
                        </RequireScope>
                      )}
                  </div>
                }
              />
            ),
          )
        )}
      </IdentityPanel>

      {reuseIssuer && reuseControl !== "none" && (
        <WorkloadIssuerPolicyDialog
          key={reuseIssuer.id}
          issuer={reuseIssuer}
          projectSlug={project.slug}
          control={reuseControl}
          open
          onOpenChange={(next) => {
            if (!next) setEditingReuse(null);
          }}
        />
      )}

      <Dialog
        open={removing !== null}
        onOpenChange={(next) => {
          if (!next && withdraw.isPending) return;
          if (!next) setRemoving(null);
        }}
      >
        <Dialog.Content>
          <Dialog.Header>
            <Dialog.Title>
              Remove {removing?.issuerName || "this platform"}&apos;s access?
            </Dialog.Title>
            <Dialog.Description>
              It can no longer sign in as {agent.name}. Sessions it already
              holds are not revoked, and you can set it up again at any time.
            </Dialog.Description>
          </Dialog.Header>
          <Dialog.Footer>
            <Button
              variant="secondary"
              disabled={withdraw.isPending}
              onClick={() => setRemoving(null)}
            >
              <Button.Text>Cancel</Button.Text>
            </Button>
            <Button
              variant="destructive-primary"
              disabled={withdraw.isPending}
              onClick={() => {
                if (removing) withdraw.mutate({ request: { id: removing.id } });
              }}
            >
              <Button.Text>
                {withdraw.isPending ? "Removing…" : "Remove access"}
              </Button.Text>
            </Button>
          </Dialog.Footer>
        </Dialog.Content>
      </Dialog>
    </>
  );
}

type FederatedAccessRow =
  | {
      kind: "runtime";
      issuer: WorkloadIssuer;
      count: number;
    }
  | {
      kind: "admission";
      admission: WorkloadAdmission;
      issuer: WorkloadIssuer | undefined;
    };

/**
 * How federated sign-in works, naming the platform when there is only one.
 */
function federatedAccessFooter(rows: FederatedAccessRow[]): string {
  const names = new Set(
    rows.map((row) =>
      row.kind === "runtime"
        ? "The assistant runtime"
        : row.admission.issuerName || row.admission.issuer,
    ),
  );
  const [only] = names;
  const subject = names.size === 1 && only ? only : "Each platform";
  return `${subject} signs in with its own short-lived tokens, so there's no key to store or rotate.`;
}

/**
 * Whether Speakeasy created this admission for one of its own assistant
 * sandboxes. Tags and names can be edited, so this requires every marker the
 * server checks before it treats an issuer as its own, plus the admission
 * name it gives each sandbox. Anything else keeps its own row and Remove.
 */
function isRuntimeAdmission(
  admission: WorkloadAdmission,
  issuer: WorkloadIssuer,
): boolean {
  return (
    isManagedRuntimeIssuer(issuer) &&
    issuer.allowAssertionReuse &&
    !issuer.allowWildcardAdmission &&
    admission.matchKind === "exact" &&
    /^kit-runtime-[0-9a-f-]{36}-[0-9a-f]{32}$/.test(admission.name)
  );
}

/**
 * One row per admission, except that an assistant's sandboxes collapse into a
 * single row per issuer. A busy assistant holds one admission per running
 * sandbox, and listing each one buried the rest of the panel.
 */
function federatedAccessRows(
  admissions: WorkloadAdmission[],
  issuers: WorkloadIssuer[],
): FederatedAccessRow[] {
  const issuerByID = new Map(issuers.map((issuer) => [issuer.id, issuer]));
  const rows: FederatedAccessRow[] = [];
  const runtimeRows = new Map<string, { count: number }>();
  for (const admission of admissions) {
    const issuer = issuerByID.get(admission.workloadIssuerId);
    if (issuer && isRuntimeAdmission(admission, issuer)) {
      const existing = runtimeRows.get(issuer.id);
      if (existing) {
        existing.count += 1;
      } else {
        const row = { kind: "runtime" as const, issuer, count: 1 };
        runtimeRows.set(issuer.id, row);
        rows.push(row);
      }
      continue;
    }
    rows.push({ kind: "admission", admission, issuer });
  }
  return rows;
}
