import { Spinner } from "@/components/ui/Spinner";
import { isKnownResourceType } from "./types";
import { invalidateAllResourceAudience } from "@gram/client/react-query/resourceAudience.js";
import { AnyField } from "@/components/moon/any-field";
import { Input } from "@/components/moon/input";
import { InputField } from "@/components/moon/input-field";

import { Checkbox } from "@/components/ui/Checkbox";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Text } from "@/components/ui/Text";
import { cn } from "@/lib/utils";
import { useAllAuthClients } from "@/lib/useAllAuthClients";
import { useOrganization } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { collectPageItems } from "@/components/sessions/collectPageItems";
import type { Role } from "@gram/client/models/components/role.js";
import { useCreateRoleMutation } from "@gram/client/react-query/createRole.js";
import { useDirectoryRoleMappings } from "@gram/client/react-query/directoryRoleMappings.js";
import {
  invalidateAllMembers,
  useMembers,
} from "@gram/client/react-query/members.js";
import { queryKeyAgents } from "@gram/client/react-query/agents.js";
import { invalidateAllRoles } from "@gram/client/react-query/roles.js";
import type { ListRolesResult } from "@gram/client/models/components/listrolesresult.js";
import { useListScopes } from "@gram/client/react-query/listScopes.js";
import { useUpdateRoleMutation } from "@gram/client/react-query/updateRole.js";
import {
  credentialChangeLines,
  type CredentialRule,
  credentialRuleChanges,
  credentialRulesKey,
  rebaseCredentialRules,
} from "./credentialAccessModel";
import {
  credentialGrantChanges,
  credentialRulesFromRole,
} from "./roleCredentialRules";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { Dialog } from "@/components/ui/Dialog";
import { Button } from "@/components/ui/Button";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { ArrowLeft, Check, Info } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import { getSelectableMembers, membersWithRole } from "./changeRoleState";
import { roleDirectorySources } from "./directorySourcesForRole";
import { GrantRuleDrawerContent } from "./GrantRuleDrawerContent";
import { RoleAccessMatrix } from "./RoleAccessMatrix";
import { RoleAssignedToTab } from "./RoleAssignedToTab";
import {
  mcpRowViews,
  platformAreas,
  reconcileImpliedViewGrants,
  roleDenies,
  viewOnlyRows,
} from "./roleMatrixModel";
import { buildRoleReadback } from "./roleReadbackModel";
import { RoleChangesPopover } from "./RoleChangesPopover";
import { RoleTemplatePicker } from "./RoleTemplatePicker";
import { roleTemplates, type RoleTemplate } from "./roleTemplates";
import { useOrgMcpServers } from "./useOrgMcpServers";

const CREDENTIALS_SECTION_ID = "role-upstream-credentials";
import type {
  RoleGrant as SdkRoleGrant,
  Scope,
} from "@gram/client/models/components/rolegrant.js";
import type { Selector } from "@gram/client/models/components/selector.js";
import type { ActivePanel, ResourceType, RoleGrant, ScopeRule } from "./types";
import {
  isProjectFilteredResourceType,
  isProjectSelectableResourceType,
  isUnrestrictedResourceType,
} from "./types";
import { resourceKindForScope } from "@/hooks/useRBAC";
import {
  isSaveDisabled,
  grantKeysString as grantKeysStringFn,
  roleNameProblem,
} from "./roleDialogState";
import {
  diffGrants,
  grantsFromRole,
  rebaseFormGrants,
  roleHoldsGrants,
  sdkGrantsFromForm,
} from "./roleGrantTransform";

// ─── Helpers ────────────────────────────────────────────────────────────────
//
// Grant ↔ form transforms live in ./roleGrantTransform — kept in a plain TS
// module so they can be unit-tested without pulling in React/react-query.

/** Determine the broadest allow level from a scope's rules. */
// Everything a permission's allow rules cover, as one selector list. A rule
// with null selectors is unrestricted, and an exception to it can name any
// resource, so null wins over the others.
function effectiveAllowSelectors(rules: ScopeRule[]): ScopeRule["selectors"] {
  const allows = rules.filter((rule) => rule.effect === "allow");
  if (allows.length === 0) return null;
  if (allows.some((rule) => rule.selectors === null)) return null;
  return allows.flatMap((rule) => rule.selectors ?? []);
}

function getAllowLevel(
  rules: ScopeRule[],
): "all" | "project" | "server" | "tool" | "annotation" | null {
  const allows = rules.filter((r) => r.effect === "allow");
  // A block with no grant beside it subtracts from what other roles grant,
  // which can be everything, so it may name anything.
  if (allows.length === 0) return rules.length > 0 ? "all" : null;
  if (allows.some((r) => r.selectors === null)) return "all";
  const allSels = allows.flatMap((r) => r.selectors ?? []);
  if (allSels.some((s) => s.projectId)) return "project";
  if (allSels.some((s) => s.disposition)) return "annotation";
  if (allSels.some((s) => s.tool)) return "tool";
  return "server";
}

/** Map an allow level to the panels available for exception rules. */
function getDenyPanels(
  allowLevel: string | null,
  resourceType?: ResourceType,
): ActivePanel[] {
  if (resourceType && isProjectSelectableResourceType(resourceType)) {
    return allowLevel === "all" ? ["servers"] : [];
  }
  if (resourceType === "inference")
    return allowLevel === "all" ? ["projects"] : [];
  if (resourceType && isProjectFilteredResourceType(resourceType)) {
    if (allowLevel === "all") return ["projects", "servers"];
    return allowLevel === "project" ? ["servers"] : [];
  }

  switch (allowLevel) {
    case "all":
      return ["projects", "servers", "tools"];
    case "project":
      return ["servers", "tools"];
    case "server":
      return ["tools"];
    case null:
    default:
      return []; // tool/annotation: already most specific, no exception possible
  }
}

// ─── Component ──────────────────────────────────────────────────────────────

/**
 * How the editor is presented. A sheet is right for a quick change from the
 * roles list; a page is right for authoring, where a role's permissions and
 * their rules are taller than a sheet can hold.
 */
type RoleEditorPresentation = "sheet" | "page";

interface CreateRoleDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editingRole?: Role | null;
  onRoleCreated?: (role: Role) => void;
  confirmAssignmentFor?: string;
  presentation?: RoleEditorPresentation;
  /**
   * Hides member and agent assignment, for flows that grant the new role some
   * other way, such as mapping it to a directory group.
   */
  hideAssignments?: boolean;
  /** Pre-fills the name of a new role, such as the group it is created for. */
  defaultName?: string;
  /**
   * Pre-selects allow grants on a new role, such as the one permission an
   * access request asked for.
   */
  defaultScopes?: Scope[];
  /**
   * The resource the default scopes were asked for. The pre-filled rules are
   * limited to it, so the new role grants no more than the request.
   */
  defaultResource?: { resourceId?: string; projectId?: string };
  /**
   * The organization's roles, so a new role can start as a copy of a built-in
   * one. Without them only the dashboard's own starting points are offered.
   */
  templateRoles?: Role[];
}

/**
 * The selectors that limit a pre-filled grant to the requested resource, in
 * the shape the rule editor reads: the resource by its id, or a project-wide
 * rule for the kinds that narrow by project. Null means unrestricted, which
 * is all a kind without resources of its own can be.
 */
function requestedSelectors(
  scope: Scope,
  resource: CreateRoleDialogProps["defaultResource"],
): Selector[] | null {
  const kind = resourceKindForScope(scope);
  if (
    !resource ||
    !isKnownResourceType(kind) ||
    isUnrestrictedResourceType(kind)
  )
    return null;
  if (resource.resourceId) {
    return [{ resourceKind: kind, resourceId: resource.resourceId }];
  }
  if (!resource.projectId) return null;
  if (kind === "mcp" || isProjectFilteredResourceType(kind)) {
    return [
      { resourceKind: kind, resourceId: "*", projectId: resource.projectId },
    ];
  }
  if (isProjectSelectableResourceType(kind)) {
    return [{ resourceKind: kind, resourceId: resource.projectId }];
  }
  return null;
}

function grantsFor(
  scopes: Scope[],
  resource: CreateRoleDialogProps["defaultResource"],
): Record<string, RoleGrant> {
  const result: Record<string, RoleGrant> = Object.create(null);
  for (const scope of scopes) {
    result[scope] = {
      scope,
      rules: [
        {
          id: crypto.randomUUID(),
          effect: "allow",
          selectors: requestedSelectors(scope, resource),
        },
      ],
    };
  }
  return result;
}

export function CreateRoleDialog({
  open,
  onOpenChange,
  editingRole,
  onRoleCreated,
  confirmAssignmentFor,
  presentation = "sheet",
  hideAssignments = false,
  defaultName = "",
  defaultScopes,
  defaultResource,
  templateRoles,
}: CreateRoleDialogProps): JSX.Element {
  const isEditing = !!editingRole;
  const isSystemRole = !!editingRole?.isSystem;

  // ─── Form state ───────────────────────────────────────────────
  const [name, setName] = useState(defaultName);
  const [description, setDescription] = useState("");
  const [grants, setGrants] = useState<Record<string, RoleGrant>>(() =>
    grantsFor(defaultScopes ?? [], defaultResource),
  );
  const [selectedMembers, setSelectedMembers] = useState<Set<string>>(
    new Set(),
  );
  const [initialMembers, setInitialMembers] = useState<Set<string>>(new Set());
  const [selectedAgents, setSelectedAgents] = useState<Set<string>>(new Set());
  const [initialAgents, setInitialAgents] = useState<Set<string>>(new Set());
  const [initialName, setInitialName] = useState("");
  const [initialDescription, setInitialDescription] = useState("");
  const [initialGrants, setInitialGrants] = useState<Record<string, RoleGrant>>(
    {},
  );
  const [credentialRules, setCredentialRules] = useState<CredentialRule[]>(() =>
    credentialRulesFromRole(undefined),
  );
  const [savedCredentialRules, setSavedCredentialRules] = useState<
    CredentialRule[]
  >(() => credentialRulesFromRole(undefined));
  // The starting point the form still matches. A role pre-filled from an
  // access request starts as its own.
  const [template, setTemplate] = useState<string | null>(
    defaultScopes && defaultScopes.length > 0 ? null : "blank",
  );
  const [startedFromLabel, setStartedFromLabel] = useState<string | null>(
    !isEditing && !(defaultScopes && defaultScopes.length > 0) ? "Blank" : null,
  );
  const [startedFromGrants, setStartedFromGrants] = useState<
    Record<string, RoleGrant>
  >({});
  const [startedFromCredentialRules, setStartedFromCredentialRules] = useState<
    CredentialRule[]
  >(() => credentialRulesFromRole(undefined));
  const [templatePickerOpen, setTemplatePickerOpen] = useState(false);
  const [activeMatrixTab, setActiveMatrixTab] = useState<string>("platform");
  const [assignmentConfirmed, setAssignmentConfirmed] = useState(false);
  const [initialized, setInitialized] = useState(false);

  // ─── Rule editor state ────────────────────────────────────────
  type DialogStep = "form" | "rule-editor";
  const [dialogStep, setDialogStep] = useState<DialogStep>("form");
  const [editingScopeSlug, setEditingScopeSlug] = useState<Scope | null>(null);
  const [editingRuleIndex, setEditingRuleIndex] = useState<number>(-1);
  const [draftRule, setDraftRule] = useState<ScopeRule | null>(null);

  // ─── Hooks ────────────────────────────────────────────────────
  const queryClient = useQueryClient();
  const organization = useOrganization();
  const { data: membersData } = useMembers();
  const members = [...(membersData?.members ?? [])].sort((a, b) =>
    a.name.localeCompare(b.name),
  );
  const sdk = useSdkClient();
  // Every page of them: an agent missing from this picker cannot be given the
  // role, and nothing on screen would say why.
  //
  // The picker is optional here, so on any error (including 403 for callers
  // without agent:read) it shows no agents instead of taking the role editor
  // down.
  const { data: agentsData } = useQuery({
    queryKey: [...queryKeyAgents({}), "all-pages"],
    queryFn: ({ signal }) =>
      collectPageItems(sdk.agents.list(undefined, undefined, { signal })),
    throwOnError: false,
  });
  // Suspended and revoked agents keep the roles they hold but cannot be given
  // new ones, so only active agents are offered. An agent already on the role
  // stays listed so re-saving does not silently drop it.
  const agents = [...(agentsData ?? [])]
    .filter(
      (agent) => agent.lifecycle === "active" || selectedAgents.has(agent.id),
    )
    .sort((a, b) => a.name.localeCompare(b.name));
  const {
    data: scopesData,
    isError: scopesError,
    refetch: refetchScopes,
  } = useListScopes();
  // Everything below reads the catalogue, so the save stays disabled until it
  // has loaded; a failed fetch says why rather than leaving the button dead.
  const scopeDefinitions = scopesData?.scopes;
  const userVisibleScopeDefinitions = useMemo(
    () =>
      (scopeDefinitions ?? []).filter(
        (scope): scope is typeof scope & { resourceType: ResourceType } =>
          scope.visibility === "user_visible" &&
          isKnownResourceType(scope.resourceType),
      ),
    [scopeDefinitions],
  );

  const mcpInventory = useOrgMcpServers(open, { includeGateways: true });
  const authClients = useAllAuthClients({ enabled: open });

  const projectList = useMemo(
    () =>
      organization.projects.map((p) => ({
        id: p.id,
        name: p.name,
        slug: p.slug,
      })),
    [organization.projects],
  );

  // The permissions the role stores, in the form's own shape. Read once per
  // role rather than per render: every read mints fresh rule ids, and the
  // editor compares these against what is on screen.
  const storedGrants = useMemo(
    () =>
      editingRole && scopesData
        ? grantsFromRole(editingRole, scopesData.scopes)
        : null,
    [editingRole, scopesData],
  );

  // ─── Initialize when editing ──────────────────────────────────
  if (editingRole && !initialized && storedGrants && membersData) {
    setName(editingRole.name);
    setDescription(editingRole.description);
    setGrants(storedGrants);
    setInitialName(editingRole.name);
    setInitialDescription(editingRole.description);
    setInitialGrants(storedGrants);
    setCredentialRules(credentialRulesFromRole(editingRole));
    setSavedCredentialRules(credentialRulesFromRole(editingRole));
    const assignedIds = new Set(membersWithRole(members, editingRole.id));
    setSelectedMembers(assignedIds);
    setInitialMembers(new Set(assignedIds));
    const assignedAgentIds = new Set(editingRole.agentIds ?? []);
    setSelectedAgents(assignedAgentIds);
    setInitialAgents(new Set(assignedAgentIds));
    setInitialized(true);
  }
  if (!editingRole && initialized) {
    setInitialized(false);
  }

  // ─── Follow the role as it is read again ──────────────────────
  //
  // The roles list keeps being refreshed while the editor is open, and a save
  // works out what to take off the role from what the form holds. So anything
  // nobody has touched here follows the role as stored: a permission or
  // credential rule the role gained since the form was filled in shows up
  // rather than sitting switched off, and saving an unrelated edit cannot take
  // it away. Changes made in the editor are left as they are, and still
  // decide what the save removes.
  if (editingRole && initialized && storedGrants) {
    if (grantKeysStringFn(storedGrants) !== grantKeysStringFn(initialGrants)) {
      setGrants((current) =>
        rebaseFormGrants({
          current,
          baseline: initialGrants,
          stored: storedGrants,
          scopes: scopesData?.scopes ?? [],
        }),
      );
      setInitialGrants(storedGrants);
    }
    const storedCredentials = credentialRulesFromRole(editingRole);
    if (
      credentialRulesKey(storedCredentials) !==
      credentialRulesKey(savedCredentialRules)
    ) {
      setCredentialRules((current) =>
        rebaseCredentialRules({
          current,
          baseline: savedCredentialRules,
          stored: storedCredentials,
        }),
      );
      setSavedCredentialRules(storedCredentials);
    }
  }

  // ─── Mutations ────────────────────────────────────────────────
  const createRole = useCreateRoleMutation({
    onSuccess: async (role) => {
      await Promise.all([
        invalidateAllRoles(queryClient),
        invalidateAllResourceAudience(queryClient),
        invalidateAllMembers(queryClient),
      ]);
      onRoleCreated?.(role);
      handleClose();
    },
  });

  const submitted = useRef<{
    credentialRules: CredentialRule[];
    name: string;
    description: string;
    formGrants: Record<string, RoleGrant>;
    grants: SdkRoleGrant[];
    members: Set<string>;
    agents: Set<string>;
  } | null>(null);

  const updateRole = useUpdateRoleMutation({
    onSuccess: async (role) => {
      // The next save is worked out against the role being edited, so it has
      // to be the role as stored now, not the list read before this save.
      queryClient.setQueriesData<ListRolesResult>(
        { queryKey: ["@gram/client", "access", "listRoles"] },
        (data) =>
          data && {
            ...data,
            roles: data.roles.map((r) => (r.id === role.id ? role : r)),
          },
      );
      await Promise.all([
        invalidateAllRoles(queryClient),
        invalidateAllResourceAudience(queryClient),
        invalidateAllMembers(queryClient),
      ]);
      const saved = submitted.current;
      // A save the server accepted can still leave a permission as it was, so
      // check what it stored before saying it saved. The form keeps the
      // change and Save stays enabled, so saving again retries it against
      // the role as stored.
      const grantsStored =
        !saved ||
        !scopeDefinitions ||
        roleHoldsGrants(role, saved.grants, scopeDefinitions);
      // Credential rules are left out of the form's grants, so check
      // them on their own against what the role stores.
      const storedCredentialRules = credentialRulesFromRole(role);
      const credentialsStored =
        !saved ||
        credentialRulesKey(storedCredentialRules) ===
          credentialRulesKey(saved.credentialRules);
      const allStored = grantsStored && credentialsStored;
      if (!allStored) {
        toast.error(
          "Some permission changes weren't saved. Check the role and save again.",
        );
      }
      // On its own page the editor stays open after a save: what was saved
      // becomes the starting point, so Save waits for the next change. The
      // sheet over the roles list closes as before.
      // The baseline is what the click sent, not the form now: an edit made
      // while the save was in flight stays unsaved and keeps Save enabled.
      if (presentation === "page" && saved) {
        setInitialName(saved.name);
        setInitialDescription(saved.description);
        if (grantsStored) setInitialGrants(saved.formGrants);
        setInitialMembers(saved.members);
        setInitialAgents(saved.agents);
        setSavedCredentialRules(storedCredentialRules);
        if (allStored) {
          setTemplate(null);
          setStartedFromLabel(null);
          setStartedFromGrants({});
          setStartedFromCredentialRules(credentialRulesFromRole(undefined));
          toast.success("Role saved");
        }
        return;
      }
      if (allStored) handleClose();
    },
  });

  const isMutating = createRole.isPending || updateRole.isPending;

  // Align implied View allows covered by Manage with the baseline so toggling
  // a Manage switch off and back on (e.g. on Admin) does not leave phantom
  // unsaved changes when every control matches the saved role.
  const reconciledGrants = useMemo(
    () =>
      scopeDefinitions
        ? reconcileImpliedViewGrants(
            grants,
            isEditing ? initialGrants : {},
            scopeDefinitions,
          )
        : grants,
    [grants, isEditing, initialGrants, scopeDefinitions],
  );

  const saveDisabled =
    !scopeDefinitions ||
    (!!confirmAssignmentFor && !assignmentConfirmed) ||
    isSaveDisabled({
      isMutating,
      isEditing,
      isSystemRole,
      credentialsChanged:
        credentialRulesKey(credentialRules) !==
        credentialRulesKey(savedCredentialRules),
      name,
      description,
      grants: reconciledGrants,
      selectedMembers,
      selectedAgents,
      initial: {
        name: initialName,
        description: initialDescription,
        grantKeys: grantKeysStringFn(initialGrants),
        members: initialMembers,
        agents: initialAgents,
      },
    });

  // ─── Scope / grant operations ─────────────────────────────────

  const updateGrants = (
    update: (previous: Record<string, RoleGrant>) => Record<string, RoleGrant>,
  ) => {
    setAssignmentConfirmed(false);
    setTemplate(null);
    setGrants(update);
  };

  const templates = useMemo(
    () => roleTemplates(userVisibleScopeDefinitions, templateRoles ?? []),
    [userVisibleScopeDefinitions, templateRoles],
  );

  // Bumped whenever the form's grants are replaced wholesale, so the grid
  // drops choices it holds on its own, such as Connect with no tools yet.
  const [matrixEpoch, setMatrixEpoch] = useState(0);
  // A template picked over permissions the person set by hand waits here
  // until they confirm replacing them.
  const [pendingTemplate, setPendingTemplate] = useState<RoleTemplate | null>(
    null,
  );
  const pickTemplate = (next: RoleTemplate) => {
    setTemplatePickerOpen(false);
    if (
      (isEditing || template === null) &&
      (Object.keys(grants).length > 0 || credentialRules.length > 0)
    ) {
      setPendingTemplate(next);
      return;
    }
    applyTemplate(next);
  };

  const applyTemplate = (next: RoleTemplate) => {
    const previous = templates.find((t) => t.key === template);
    const nextGrants = next.grants();
    if (isEditing) {
      // Risk policy grants live outside the role editor; replacing permissions
      // from a template must leave them intact.
      for (const [scope, grant] of Object.entries(initialGrants)) {
        if (scope.startsWith("risk_policy:")) {
          nextGrants[scope] = grant;
        }
      }
    }
    const nextCredentials = next.credentialRules();
    setAssignmentConfirmed(false);
    setGrants(nextGrants);
    setCredentialRules(nextCredentials);
    setTemplate(next.key);
    setStartedFromLabel(next.label);
    setStartedFromGrants(nextGrants);
    setStartedFromCredentialRules(nextCredentials);
    setMatrixEpoch((epoch) => epoch + 1);
    // A name the person typed stays; one a template put there follows it.
    if (!isEditing && (name.trim() === "" || name === previous?.name)) {
      setName(next.name);
    }
  };

  const sameSet = (a: Set<string>, b: Set<string>) =>
    a.size === b.size && [...a].every((id) => b.has(id));
  const credentialsChanged =
    credentialRulesKey(credentialRules) !==
    credentialRulesKey(savedCredentialRules);
  // Whether an existing role differs from what is stored, so it can be put
  // back in one step.
  const canReset =
    isEditing &&
    initialized &&
    (name !== initialName ||
      description !== initialDescription ||
      grantKeysStringFn(reconciledGrants) !==
        grantKeysStringFn(initialGrants) ||
      credentialsChanged ||
      !sameSet(selectedMembers, initialMembers) ||
      !sameSet(selectedAgents, initialAgents));
  const resetToSaved = () => {
    setName(initialName);
    setDescription(initialDescription);
    setGrants(initialGrants);
    setCredentialRules(savedCredentialRules);
    setSelectedMembers(new Set(initialMembers));
    setSelectedAgents(new Set(initialAgents));
    setTemplate(null);
    setStartedFromLabel(null);
    setStartedFromGrants({});
    setStartedFromCredentialRules(credentialRulesFromRole(undefined));
    setAssignmentConfirmed(false);
    setMatrixEpoch((epoch) => epoch + 1);
  };

  const openRuleEditor = (scopeSlug: Scope, ruleIndex: number) => {
    setEditingScopeSlug(scopeSlug);
    setEditingRuleIndex(ruleIndex);

    const grant = grants[scopeSlug];
    if (ruleIndex >= 0 && grant?.rules[ruleIndex]) {
      // Edit existing rule — clone it as draft
      setDraftRule({ ...grant.rules[ruleIndex]! });
    } else {
      // New exception rule, or edit the existing exception if one already exists.
      const existingDenyIdx = grant?.rules.findIndex(
        (r) => r.effect === "deny",
      );
      if (existingDenyIdx !== undefined && existingDenyIdx >= 0) {
        // Edit the existing exception rule instead of creating a new one.
        setEditingRuleIndex(existingDenyIdx);
        setDraftRule({ ...grant!.rules[existingDenyIdx]! });
      } else {
        setDraftRule({
          id: crypto.randomUUID(),
          effect: "deny",
          selectors: [],
        });
      }
    }
    setDialogStep("rule-editor");
  };

  // Escape, the X, and the backdrop mean "leave it as it was", so they close
  // the editor without writing the draft back.
  const discardRuleEditor = () => {
    setDialogStep("form");
    setTimeout(() => {
      setEditingScopeSlug(null);
      setEditingRuleIndex(-1);
      setDraftRule(null);
    }, 300);
  };

  const saveAndCloseRuleEditor = () => {
    if (draftRule && editingScopeSlug) {
      const hasContent =
        draftRule.selectors === null || draftRule.selectors.length > 0;
      if (hasContent) {
        updateGrants((prev) => {
          const grant = prev[editingScopeSlug] ?? {
            scope: editingScopeSlug,
            rules: [],
          };
          let rules = [...grant.rules];
          if (editingRuleIndex >= 0 && editingRuleIndex < rules.length) {
            // Editing existing rule — replace in place. Standing exclusions
            // live independently and stay intact when an allow's scope changes.
            rules[editingRuleIndex] = draftRule;
          } else if (draftRule.effect === "deny") {
            // One exception per scope: replace any existing exception.
            rules = rules.filter((r) => r.effect !== "deny");
            rules.push(draftRule);
          } else {
            rules.push(draftRule);
          }
          return {
            ...prev,
            [editingScopeSlug]: { scope: editingScopeSlug, rules },
          };
        });
      }
    }
    setDialogStep("form");
    setTimeout(() => {
      setEditingScopeSlug(null);
      setEditingRuleIndex(-1);
      setDraftRule(null);
    }, 300);
  };

  // ─── Group operations ─────────────────────────────────────────

  // ─── Member operations ────────────────────────────────────────

  const toggleMember = (memberId: string) => {
    setSelectedMembers((prev) => {
      const next = new Set(prev);
      if (next.has(memberId)) next.delete(memberId);
      else next.add(memberId);
      return next;
    });
  };

  const toggleAgent = (agentId: string) => {
    setSelectedAgents((prev) => {
      const next = new Set(prev);
      if (next.has(agentId)) next.delete(agentId);
      else next.add(agentId);
      return next;
    });
  };

  const toggleAllMembers = () => {
    const selectableMembers = getSelectableMembers(
      members,
      isEditing,
      editingRole?.id,
    );
    setSelectedMembers((prev) => {
      const allSelected = selectableMembers.every((m) => prev.has(m.id));
      const next = new Set(prev);
      for (const m of selectableMembers) {
        if (allSelected) next.delete(m.id);
        else next.add(m.id);
      }
      return next;
    });
  };

  // ─── Submit ───────────────────────────────────────────────────

  // The grants the form holds now, in the shape the save sends.
  const pendingGrants = useMemo(
    () =>
      scopeDefinitions
        ? sdkGrantsFromForm(reconciledGrants, scopeDefinitions)
        : [],
    [reconciledGrants, scopeDefinitions],
  );

  // Number of unsaved edits shown in the sticky save bar.
  const unsavedChangeCount = useMemo(() => {
    if (!scopeDefinitions) return 0;
    if (isEditing && !initialized) return 0;
    let count = 0;
    if (isEditing) {
      if (name !== initialName) count += 1;
      if (description !== initialDescription) count += 1;
      const grantDiff = diffGrants(
        sdkGrantsFromForm(initialGrants, scopeDefinitions),
        pendingGrants,
      );
      count += grantDiff.addGrants.length + grantDiff.removeGrants.length;
      const credDiff = credentialRuleChanges(
        savedCredentialRules,
        credentialRules,
      );
      count += credDiff.add.length + credDiff.remove.length;
      for (const id of selectedMembers) {
        if (!initialMembers.has(id)) count += 1;
      }
      for (const id of initialMembers) {
        if (!selectedMembers.has(id)) count += 1;
      }
      for (const id of selectedAgents) {
        if (!initialAgents.has(id)) count += 1;
      }
      for (const id of initialAgents) {
        if (!selectedAgents.has(id)) count += 1;
      }
      return count;
    }
    if (name.trim()) count += 1;
    if (description.trim()) count += 1;
    count += pendingGrants.length;
    count += credentialRules.length;
    count += selectedMembers.size;
    count += selectedAgents.size;
    return count;
  }, [
    scopeDefinitions,
    isEditing,
    initialized,
    name,
    initialName,
    description,
    initialDescription,
    initialGrants,
    pendingGrants,
    savedCredentialRules,
    credentialRules,
    selectedMembers,
    initialMembers,
    selectedAgents,
    initialAgents,
  ]);

  const changesSinceTemplate = useMemo(() => {
    if (!scopeDefinitions || !startedFromLabel) return 0;
    const compared = reconcileImpliedViewGrants(
      grants,
      startedFromGrants,
      scopeDefinitions,
    );
    const d = diffGrants(
      sdkGrantsFromForm(startedFromGrants, scopeDefinitions),
      sdkGrantsFromForm(compared, scopeDefinitions),
    );
    const c = credentialRuleChanges(
      startedFromCredentialRules,
      credentialRules,
    );
    return (
      d.addGrants.length +
      d.removeGrants.length +
      c.add.length +
      c.remove.length
    );
  }, [
    scopeDefinitions,
    startedFromLabel,
    startedFromGrants,
    startedFromCredentialRules,
    grants,
    credentialRules,
  ]);

  const readbackAreas = useMemo(
    () => platformAreas(userVisibleScopeDefinitions),
    [userVisibleScopeDefinitions],
  );
  const readbackRowViews = useMemo(
    () => mcpRowViews(mcpInventory.groups, projectList),
    [mcpInventory.groups, projectList],
  );
  const readbackViewOnly = useMemo(
    () => viewOnlyRows(readbackRowViews),
    [readbackRowViews],
  );
  const readbackDenies = useMemo(
    () =>
      roleDenies(
        grants,
        mcpInventory.settled ? readbackRowViews.map((v) => v.row) : null,
        readbackAreas,
        readbackViewOnly,
      ),
    [
      grants,
      mcpInventory.settled,
      readbackRowViews,
      readbackAreas,
      readbackViewOnly,
    ],
  );
  const baselineReadbackDenies = useMemo(
    () =>
      isEditing
        ? roleDenies(
            initialGrants,
            mcpInventory.settled ? readbackRowViews.map((v) => v.row) : null,
            readbackAreas,
            readbackViewOnly,
          )
        : [],
    [
      isEditing,
      initialGrants,
      mcpInventory.settled,
      readbackRowViews,
      readbackAreas,
      readbackViewOnly,
    ],
  );

  const liveCredentialChangeLines = useMemo(() => {
    const lines = credentialChangeLines(
      isEditing ? savedCredentialRules : credentialRulesFromRole(undefined),
      credentialRules,
      new Map((authClients.data ?? []).map((c) => [c.id, c])),
      new Map(projectList.map((p) => [p.id, p.name])),
    );
    return lines.map((line) => ({
      text: `${line.verb} ${line.what}`,
      kind: (line.verb === "Can use" || line.verb === "Block lifted"
        ? "add"
        : "remove") as "add" | "remove",
    }));
  }, [
    isEditing,
    savedCredentialRules,
    credentialRules,
    authClients.data,
    projectList,
  ]);

  const liveMetadataChanges = useMemo(() => {
    const lines: string[] = [];
    if (isEditing) {
      if (!isSystemRole && name !== initialName) {
        lines.push(`Name changed to "${name.trim()}"`);
      }
      if (!isSystemRole && description !== initialDescription) {
        lines.push("Description updated");
      }
      const addedM = [...selectedMembers].filter(
        (id) => !initialMembers.has(id),
      ).length;
      const removedM = [...initialMembers].filter(
        (id) => !selectedMembers.has(id),
      ).length;
      const addedA = [...selectedAgents].filter(
        (id) => !initialAgents.has(id),
      ).length;
      const removedA = [...initialAgents].filter(
        (id) => !selectedAgents.has(id),
      ).length;
      if (addedM > 0) {
        lines.push(`Assign ${addedM} ${addedM === 1 ? "member" : "members"}`);
      }
      if (removedM > 0) {
        lines.push(
          `Remove ${removedM} ${removedM === 1 ? "member" : "members"}`,
        );
      }
      if (addedA > 0) {
        lines.push(`Assign ${addedA} ${addedA === 1 ? "agent" : "agents"}`);
      }
      if (removedA > 0) {
        lines.push(`Remove ${removedA} ${removedA === 1 ? "agent" : "agents"}`);
      }
    } else {
      if (name.trim()) lines.push(`Name set to "${name.trim()}"`);
      if (description.trim()) lines.push("Description added");
      if (selectedMembers.size > 0) {
        lines.push(
          `Assign ${selectedMembers.size} ${selectedMembers.size === 1 ? "member" : "members"}`,
        );
      }
      if (selectedAgents.size > 0) {
        lines.push(
          `Assign ${selectedAgents.size} ${selectedAgents.size === 1 ? "agent" : "agents"}`,
        );
      }
    }
    return lines;
  }, [
    isEditing,
    isSystemRole,
    name,
    initialName,
    description,
    initialDescription,
    selectedMembers,
    initialMembers,
    selectedAgents,
    initialAgents,
  ]);

  const roleReadback = useMemo(
    () =>
      buildRoleReadback({
        grants: reconciledGrants,
        baselineGrants: isEditing ? initialGrants : {},
        credentialRules,
        areas: readbackAreas,
        rowViews: readbackRowViews,
        projects: projectList,
        clients: authClients.data ?? null,
        denies: readbackDenies,
        baselineDenies: baselineReadbackDenies,
        metadataChanges: liveMetadataChanges,
        credentialChangeLines: liveCredentialChangeLines,
      }),
    [
      reconciledGrants,
      isEditing,
      initialGrants,
      credentialRules,
      readbackAreas,
      readbackRowViews,
      projectList,
      authClients.data,
      readbackDenies,
      baselineReadbackDenies,
      liveMetadataChanges,
      liveCredentialChangeLines,
    ],
  );

  // The number in the footer is the length of the list it opens. An edit the
  // list has no line for still counts as something to save.
  const changeCount = roleReadback.changes.length || unsavedChangeCount;

  const effectiveMemberCount = isEditing
    ? Math.max(editingRole?.memberCount ?? 0, selectedMembers.size)
    : selectedMembers.size;

  const directoryMappingsQuery = useDirectoryRoleMappings(
    undefined,
    undefined,
    {
      enabled:
        open && !hideAssignments && !!organization.scimEnabled && !!editingRole,
      throwOnError: false,
    },
  );
  const directorySourcesList = useMemo(
    () =>
      editingRole && directoryMappingsQuery.data
        ? roleDirectorySources(
            directoryMappingsQuery.data,
            members,
            editingRole,
          )
        : [],
    [editingRole, directoryMappingsQuery.data, members],
  );
  const assignedTabCount = useMemo(() => {
    const agentPart = `${selectedAgents.size} ${selectedAgents.size === 1 ? "agent" : "agents"}`;
    if (organization.scimEnabled) {
      const groupCount = directorySourcesList.length;
      const groupPart =
        groupCount === 0
          ? "No groups"
          : `${groupCount} ${groupCount === 1 ? "group" : "groups"}`;
      return `${groupPart} · ${agentPart}`;
    }
    const peoplePart = `${selectedMembers.size} ${selectedMembers.size === 1 ? "person" : "people"}`;
    return `${peoplePart} · ${agentPart}`;
  }, [
    organization.scimEnabled,
    directorySourcesList.length,
    selectedMembers.size,
    selectedAgents.size,
  ]);

  const handleSubmit = () => {
    const sdkGrants = pendingGrants;
    const credentials = credentialRules;
    if (!scopeDefinitions) return;

    if (isEditing) {
      const scopeChanges = diffGrants(
        sdkGrantsFromForm(storedGrants ?? {}, scopeDefinitions),
        sdkGrants,
      );
      // Removals use the role's stored selectors, so only the credential
      // types whose rule changed are rewritten.
      const credentialChanges = credentialGrantChanges(
        editingRole,
        credentials,
      );
      const addGrants = [
        ...scopeChanges.addGrants,
        ...credentialChanges.addGrants,
      ];
      const removeGrants = [
        ...scopeChanges.removeGrants,
        ...credentialChanges.removeGrants,
      ];
      submitted.current = {
        credentialRules: credentials,
        name,
        description,
        formGrants: reconciledGrants,
        grants: sdkGrants,
        members: new Set(selectedMembers),
        agents: new Set(selectedAgents),
      };

      updateRole.mutate({
        request: {
          updateRoleForm: {
            id: editingRole.id,
            // System role name/description are platform-managed; permissions
            // (grants) are per-org and editable.
            ...(isSystemRole
              ? { addGrants, removeGrants }
              : {
                  // An unchanged name is not sent: the server checks any name
                  // it is given, and one imported with punctuation would
                  // refuse an edit that only changes grants.
                  ...(name !== initialName ? { name } : {}),
                  description,
                  addGrants,
                  removeGrants,
                }),
            memberIds:
              selectedMembers.size > 0
                ? Array.from(selectedMembers)
                : undefined,
            // Agent membership is declarative: an agent has no other surface
            // to be taken off a role on.
            agentIds: Array.from(selectedAgents),
          },
        },
      });
    } else {
      createRole.mutate({
        request: {
          createRoleForm: {
            name,
            description: description.trim() || undefined,
            grants: [
              ...sdkGrants,
              ...credentialGrantChanges(undefined, credentials).addGrants,
            ],
            memberIds:
              selectedMembers.size > 0
                ? Array.from(selectedMembers)
                : undefined,
            ...(selectedAgents.size > 0
              ? { agentIds: Array.from(selectedAgents) }
              : {}),
          },
        },
      });
    }
  };

  // ─── Close / reset ────────────────────────────────────────────

  const handleClose = () => {
    setName("");
    setDescription("");
    setGrants({});
    setCredentialRules(credentialRulesFromRole(undefined));
    setSavedCredentialRules(credentialRulesFromRole(undefined));
    setSelectedMembers(new Set());
    setInitialMembers(new Set());
    setSelectedAgents(new Set());
    setInitialAgents(new Set());
    setInitialName("");
    setInitialDescription("");
    setInitialGrants({});
    setTemplate("blank");
    setStartedFromLabel(!isEditing ? "Blank" : null);
    setStartedFromGrants({});
    setStartedFromCredentialRules(credentialRulesFromRole(undefined));
    setTemplatePickerOpen(false);
    setActiveMatrixTab("platform");
    setAssignmentConfirmed(false);
    setInitialized(false);
    setDialogStep("form");
    setEditingScopeSlug(null);
    setEditingRuleIndex(-1);
    setDraftRule(null);
    onOpenChange(false);
  };

  // ─── Derived for slide panel ──────────────────────────────────

  const editingScopeDef = editingScopeSlug
    ? userVisibleScopeDefinitions.find((s) => s.slug === editingScopeSlug)
    : null;

  // Exception constraints: an exception must be narrower than the broadest allow.
  const editingGrantRules = editingScopeSlug
    ? (grants[editingScopeSlug]?.rules ?? [])
    : [];
  const allowLevel = getAllowLevel(editingGrantRules);
  const denyAllowedPanels = getDenyPanels(
    allowLevel,
    editingScopeDef?.resourceType,
  );
  const stepOffset =
    dialogStep === "rule-editor" ? "-translate-x-full" : "translate-x-0";

  // ─── Render ───────────────────────────────────────────────────

  const isPage = presentation === "page";
  const Frame = isPage ? PageFrame : SheetFrame;
  // Sheet chrome is Radix Dialog chrome: on a page there is no Dialog for it
  // to live in, so the same slots render as plain elements.
  const Header = isPage ? PageHeaderSlot : SheetHeader;
  const Title = isPage ? PageTitleSlot : SheetTitle;
  const Description = isPage ? PageDescriptionSlot : SheetDescription;
  const Footer = isPage ? PageFooterSlot : SheetFooter;

  return (
    <Frame open={open} onClose={handleClose}>
      {/* The sheet's header doubles as the rule editor's title bar. On a page
          the modal carries its own title, so rendering this header when the
          step changes only pushed the form down behind the modal. */}
      {!isPage && (
        <Header className={cn(!isPage && "border-border border-b")}>
          <Title>
            {dialogStep === "rule-editor" && editingScopeDef ? (
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={saveAndCloseRuleEditor}
                  className="text-muted-foreground hover:text-foreground -ml-1 p-1 transition-colors"
                >
                  <ArrowLeft className="h-4 w-4" />
                </button>
                <span>
                  {editingRuleIndex >= 0 ? "Edit" : "Create"} exception rule
                </span>
              </div>
            ) : isEditing ? (
              "Edit Role"
            ) : (
              "Create Role"
            )}
          </Title>
          {dialogStep === "rule-editor" && draftRule && (
            <Description className="text-muted-foreground mr-5 ml-7 line-clamp-2 text-xs">
              Exclude specific resources that the allow rule would otherwise
              permit.
            </Description>
          )}
        </Header>
      )}

      <div className={cn("relative flex-1", !isPage && "overflow-hidden")}>
        <div
          className={cn(
            "flex h-full",
            !isPage && "transition-transform duration-300 ease-in-out",
            !isPage && stepOffset,
          )}
        >
          {/* ─── Panel 1: Role form ─── */}
          <div
            className={cn(
              "w-full shrink-0 overflow-y-auto",
              // On a page the surrounding layout already sets the gutter;
              // adding the sheet's would indent the form past the title.
              isPage ? "space-y-6 pt-2" : "space-y-4 px-4 pt-3",
            )}
          >
            <>
              <div
                className={cn("grid gap-4", isPage && "md:grid-cols-[2fr_3fr]")}
              >
                <InputField
                  label="Name"
                  placeholder="e.g., Project Manager"
                  required
                  autoFocus
                  disabled={editingRole?.isSystem}
                  value={name}
                  // Only a new or changed name is checked. A saved one, such as a
                  // system role's or one imported from the directory, was
                  // accepted already, and an error on it would have no fix.
                  error={
                    editingRole && name === initialName
                      ? undefined
                      : (roleNameProblem(name) ?? undefined)
                  }
                  onChange={(e) => setName(e.target.value)}
                />

                <AnyField
                  label="Description"
                  // Beside the name on a page, the field matches it: one line,
                  // and no "optional" tag to push its label off the name's. A
                  // description that already has line breaks keeps the
                  // textarea, since a one-line input would strip them.
                  optionality={isPage ? "hidden" : "visible"}
                  render={(props) =>
                    isPage && !description.includes("\n") ? (
                      <Input
                        {...props}
                        disabled={editingRole?.isSystem}
                        placeholder="Describe what this role can do..."
                        value={description}
                        onChange={(e) => setDescription(e.target.value)}
                      />
                    ) : (
                      <textarea
                        {...props}
                        rows={2}
                        disabled={editingRole?.isSystem}
                        placeholder="Describe what this role can do..."
                        value={description}
                        onChange={(e) => setDescription(e.target.value)}
                        className="border-input placeholder:text-muted-foreground focus-visible:ring-ring flex w-full resize-none border bg-transparent px-3 py-2 text-sm focus-visible:ring-1 focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-50"
                      />
                    )
                  }
                />
              </div>

              {isSystemRole && (
                // Quieter than a banner: the fields it describes are right
                // above it, and already visibly disabled.
                <Text muted small>
                  Built-in role. Speakeasy manages its name and description; its
                  permissions are yours to change.
                </Text>
              )}

              <div className="border-border bg-muted/30 flex flex-wrap items-center gap-3 border px-4 py-3">
                <Info
                  aria-hidden="true"
                  className="text-muted-foreground size-4 shrink-0"
                />
                <div className="min-w-0 flex-1 text-sm">
                  {startedFromLabel ? (
                    <>
                      <span className="font-medium">
                        Started from {startedFromLabel}
                      </span>
                      {changesSinceTemplate > 0 && (
                        <span className="text-muted-foreground">
                          {" "}
                          · {changesSinceTemplate}{" "}
                          {changesSinceTemplate === 1 ? "change" : "changes"}{" "}
                          since
                        </span>
                      )}
                    </>
                  ) : (
                    <>
                      <span className="font-medium">Custom permissions</span>
                      {changeCount > 0 && (
                        <span className="text-muted-foreground">
                          {" "}
                          · {changeCount}{" "}
                          {changeCount === 1 ? "change" : "changes"} since
                        </span>
                      )}
                    </>
                  )}
                </div>
                <Button
                  type="button"
                  variant="tertiary"
                  size="sm"
                  onClick={() => setTemplatePickerOpen(true)}
                >
                  <Button.Text>Start from another role</Button.Text>
                </Button>
              </div>

              <Dialog
                open={templatePickerOpen}
                onOpenChange={setTemplatePickerOpen}
              >
                <Dialog.Content className="sm:max-w-3xl">
                  <Dialog.Header>
                    <Dialog.Title>Start from another role</Dialog.Title>
                    <Dialog.Description>
                      Pick a starting point to copy its permissions into this
                      editor. Name, members and agents stay as they are.
                    </Dialog.Description>
                  </Dialog.Header>
                  <RoleTemplatePicker
                    templates={templates}
                    selected={template}
                    onPick={pickTemplate}
                  />
                </Dialog.Content>
              </Dialog>
              <ConfirmDialog
                open={!!pendingTemplate}
                onOpenChange={(open) => {
                  if (!open) setPendingTemplate(null);
                }}
                title="Replace this role's permissions?"
                description={`Starting from ${pendingTemplate?.label ?? "a template"} replaces the permissions you have set so far. Name, members and agents stay.`}
                confirmLabel="Replace permissions"
                confirmVariant="primary"
                onConfirm={() => {
                  if (pendingTemplate) applyTemplate(pendingTemplate);
                  setPendingTemplate(null);
                }}
              />

              {/* ─── Permissions & Assignments ─── */}
              <RoleAccessMatrix
                key={matrixEpoch}
                grants={grants}
                onChange={updateGrants}
                scopes={userVisibleScopeDefinitions}
                projects={projectList}
                inventory={mcpInventory}
                // An existing role's grants replace the form once they load, so
                // the grid waits for them rather than take edits that would be
                // overwritten.
                loading={isEditing && !initialized}
                markAgentIneligible={selectedAgents.size > 0}
                memberCount={effectiveMemberCount}
                activeTab={activeMatrixTab}
                onActiveTabChange={setActiveMatrixTab}
                onEditRule={openRuleEditor}
                credentials={{
                  sectionId: CREDENTIALS_SECTION_ID,
                  rules: credentialRules,
                  onChange: (next) => {
                    setAssignmentConfirmed(false);
                    setTemplate(null);
                    setCredentialRules(next);
                  },
                  clients: authClients.data ?? null,
                  clientsError: authClients.isError,
                  onRetry: () => void authClients.refetch(),
                  disabled: isEditing && !initialized,
                }}
                assignedTab={
                  hideAssignments
                    ? undefined
                    : {
                        count: assignedTabCount,
                        content: (
                          <RoleAssignedToTab
                            scimEnabled={!!organization.scimEnabled}
                            editingRole={editingRole ?? null}
                            isEditing={isEditing}
                            members={members}
                            selectedMembers={selectedMembers}
                            onToggleMember={toggleMember}
                            onToggleAllMembers={toggleAllMembers}
                            agents={agents}
                            selectedAgents={selectedAgents}
                            onToggleAgent={toggleAgent}
                            directorySources={{
                              sources: directorySourcesList,
                              isPending: directoryMappingsQuery.isPending,
                              isError: directoryMappingsQuery.isError,
                              onRetry: () =>
                                void directoryMappingsQuery.refetch(),
                            }}
                          />
                        ),
                      }
                }
              />
            </>
          </div>

          {/* ─── Panel 2: Rule editor ─── */}
          {/* In a sheet it slides in as a second step. On a page there is no
              second step to slide to, so the same content opens as a modal
              over the row it belongs to. */}
          <RuleEditorFrame
            isPage={isPage}
            open={dialogStep === "rule-editor"}
            title={`${editingRuleIndex >= 0 ? "Edit" : "Create"} exception rule`}
            description="Exclude specific resources that the allow rule would otherwise permit."
            onDone={saveAndCloseRuleEditor}
            onDismiss={discardRuleEditor}
          >
            {editingScopeDef && draftRule && (
              <>
                {/* Resource picker */}
                <GrantRuleDrawerContent
                  resourceType={editingScopeDef.resourceType}
                  scope={editingScopeSlug!}
                  selectors={draftRule.selectors}
                  onChangeSelectors={(sels) =>
                    setDraftRule((prev) =>
                      prev ? { ...prev, selectors: sels } : null,
                    )
                  }
                  annotations={draftRule.annotations}
                  onChangeAnnotations={(annotations) =>
                    setDraftRule((prev) =>
                      prev ? { ...prev, annotations } : null,
                    )
                  }
                  isDeny={draftRule.effect === "deny"}
                  allowedPanels={
                    draftRule.effect === "deny"
                      ? denyAllowedPanels
                      : editingScopeSlug === "mcp:create"
                        ? ["all", "projects"]
                        : undefined
                  }
                  // An exception can subtract from anything the permission
                  // allows, so the picker is offered every allow rule's
                  // coverage — and unrestricted coverage (null) wins outright.
                  allowSelectors={
                    draftRule.effect === "deny" && editingScopeSlug
                      ? effectiveAllowSelectors(
                          grants[editingScopeSlug]?.rules ?? [],
                        )
                      : undefined
                  }
                />
              </>
            )}
          </RuleEditorFrame>
        </div>
      </div>

      {dialogStep === "rule-editor" && !isPage && (
        <Footer className="border-border flex-row justify-end border-t">
          <Button variant="primary" onClick={saveAndCloseRuleEditor}>
            <Button.LeftIcon>
              <Check className="h-4 w-4" />
            </Button.LeftIcon>
            <Button.Text>Done</Button.Text>
          </Button>
        </Footer>
      )}

      {(dialogStep !== "rule-editor" || isPage) && (
        <Footer
          className={cn(
            "border-border flex-col border-t",
            isPage && "bg-card sticky bottom-0 z-30 -mx-8 mt-6 px-8 py-3",
          )}
        >
          {confirmAssignmentFor && !isEditing && (
            <label className="flex cursor-pointer items-start gap-3 self-stretch text-left">
              <Checkbox
                checked={assignmentConfirmed}
                onCheckedChange={(checked) =>
                  setAssignmentConfirmed(checked === true)
                }
                aria-label="Confirm role assignment"
                className="mt-0.5"
              />
              <Text variant="body" className="text-sm">
                Assign <strong>{confirmAssignmentFor}</strong> to this role
                after creation. I reviewed all permissions configured above.
              </Text>
            </label>
          )}
          {scopesError && (
            <div className="flex items-center justify-between gap-3 self-stretch">
              <Text variant="body" className="text-destructive text-sm">
                Failed to load permissions, so the role can&rsquo;t be saved
                yet.
              </Text>
              <Button
                variant="secondary"
                size="sm"
                onClick={() => void refetchScopes()}
              >
                Retry
              </Button>
            </div>
          )}
          <div className="flex flex-wrap items-center gap-3 self-stretch">
            {changeCount > 0 ? (
              <RoleChangesPopover
                readback={roleReadback}
                count={changeCount}
                isEditing={isEditing}
                memberCount={effectiveMemberCount}
              />
            ) : (
              <Text muted small>
                No changes
              </Text>
            )}
            <div className="ml-auto flex items-center gap-2">
              {canReset && (
                <Button variant="tertiary" size="sm" onClick={resetToSaved}>
                  <Button.Text>Reset</Button.Text>
                </Button>
              )}
              <Button variant="secondary" onClick={handleClose}>
                <Button.Text>Cancel</Button.Text>
              </Button>
              <Button onClick={handleSubmit} disabled={saveDisabled}>
                {isMutating && (
                  <Button.LeftIcon>
                    <Spinner className="mr-0" />
                  </Button.LeftIcon>
                )}
                <Button.Text>
                  {isEditing
                    ? isMutating
                      ? "Saving…"
                      : "Save role"
                    : isMutating
                      ? "Creating…"
                      : "Create role"}
                </Button.Text>
              </Button>
            </div>
          </div>
        </Footer>
      )}
    </Frame>
  );
}

/**
 * Where the rule editor lives. The sheet slides it in as a second step; the
 * page opens it as a modal, so the page keeps the role in view behind it.
 */
function RuleEditorFrame({
  isPage,
  open,
  title,
  description,
  onDone,
  onDismiss,
  children,
}: {
  isPage: boolean;
  open: boolean;
  title: string;
  description: string;
  onDone: () => void;
  /** Escape, the X, or the backdrop: leave the rule as it was. */
  onDismiss: () => void;
  children: React.ReactNode;
}): JSX.Element {
  if (!isPage) {
    return (
      <div className="flex w-full shrink-0 flex-col overflow-hidden">
        {children}
      </div>
    );
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next) onDismiss();
      }}
    >
      <Dialog.Content className="flex max-h-[80vh] flex-col sm:max-w-2xl">
        <Dialog.Header>
          <Dialog.Title>{title}</Dialog.Title>
          <Dialog.Description>{description}</Dialog.Description>
        </Dialog.Header>
        <div className="min-h-0 flex-1 space-y-3 overflow-y-auto py-2">
          {children}
        </div>
        <div className="flex justify-end pt-2">
          <Button variant="primary" onClick={onDone}>
            <Button.LeftIcon>
              <Check className="h-4 w-4" />
            </Button.LeftIcon>
            <Button.Text>Done</Button.Text>
          </Button>
        </div>
      </Dialog.Content>
    </Dialog>
  );
}

/** Sheet chrome: the editor opened over the roles list. */
function SheetFrame({
  open,
  onClose,
  children,
}: {
  open: boolean;
  onClose: () => void;
  children: React.ReactNode;
}): JSX.Element {
  return (
    <Sheet open={open} onOpenChange={onClose}>
      <SheetContent
        side="right"
        className={cn(
          "flex w-full flex-col gap-1 overflow-hidden sm:max-w-2xl",
        )}
      >
        {children}
      </SheetContent>
    </Sheet>
  );
}

function PageHeaderSlot({
  className,
  children,
}: {
  className?: string;
  children: React.ReactNode;
}): JSX.Element {
  return (
    <div className={cn("flex flex-col gap-1 pb-4", className)}>{children}</div>
  );
}

function PageTitleSlot({
  children,
}: {
  children: React.ReactNode;
}): JSX.Element {
  return <h2 className="text-display-xs font-thin">{children}</h2>;
}

function PageDescriptionSlot({
  className,
  children,
}: {
  className?: string;
  children: React.ReactNode;
}): JSX.Element {
  return (
    <p className={cn("text-muted-foreground text-sm", className)}>{children}</p>
  );
}

function PageFooterSlot({
  className,
  children,
}: {
  className?: string;
  children: React.ReactNode;
}): JSX.Element {
  return (
    <div className={cn("flex flex-row justify-end gap-2", className)}>
      {children}
    </div>
  );
}

/** Page chrome: the editor as its own route, with room to work. */
function PageFrame({
  children,
}: {
  open: boolean;
  onClose: () => void;
  children: React.ReactNode;
}): JSX.Element {
  return <div className="flex w-full flex-col gap-1">{children}</div>;
}

// ─── Sub-components ─────────────────────────────────────────────────────────
