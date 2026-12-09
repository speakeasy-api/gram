import { Spinner } from "@/components/ui/Spinner";
import { isKnownResourceType } from "./types";
import { invalidateAllResourceAudience } from "@gram/client/react-query/resourceAudience.js";
import { AnyField } from "@/components/moon/any-field";
import { Input } from "@/components/moon/input";
import { InputField } from "@/components/moon/input-field";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/Avatar";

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
import {
  invalidateAllMembers,
  useMembers,
} from "@gram/client/react-query/members.js";
import { queryKeyAgents } from "@gram/client/react-query/agents.js";
import { invalidateAllRoles } from "@gram/client/react-query/roles.js";
import type { ListRolesResult } from "@gram/client/models/components/listrolesresult.js";
import { useListScopes } from "@gram/client/react-query/listScopes.js";
import { useUpdateRoleMutation } from "@gram/client/react-query/updateRole.js";
import { CredentialAccessTable } from "./CredentialAccessTable";
import { ReviewGrantsStep } from "./ReviewGrantsStep";
import {
  addedPermissions,
  liftedExceptions,
  removedToolKindRules,
  reviewNeedsConfirmation,
  type AddedPermission,
  type NewHolders,
} from "./reviewGrants";
import { scopeCatalogue } from "./scopeCatalogue";
import {
  type CredentialChangeLine,
  credentialChangeLines,
  credentialChangesGiveAccess,
  type CredentialRule,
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
import { ArrowLeft, Ban, Bot, Check, ChevronRight } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import {
  getSelectableMembers,
  isMemberLockedToRole,
  membersWithRole,
} from "./changeRoleState";
import { GrantRuleDrawerContent } from "./GrantRuleDrawerContent";
import { RoleAccessMatrix } from "./RoleAccessMatrix";
import {
  denyCountLabel,
  mcpRowViews,
  platformAreas,
  roleDenies,
  viewOnlyRows,
} from "./roleMatrixModel";
import { RoleTemplatePicker } from "./RoleTemplatePicker";
import { roleTemplates, type RoleTemplate } from "./roleTemplates";
import { useOrgMcpServers } from "./useOrgMcpServers";

const CREDENTIALS_SECTION_ID = "role-upstream-credentials";
import { RoleDirectorySources } from "./RoleDirectorySources";
import type {
  RoleGrant as SdkRoleGrant,
  Scope,
} from "@gram/client/models/components/rolegrant.js";
import type {
  Disposition,
  Selector,
} from "@gram/client/models/components/selector.js";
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
  applyRemoveRule,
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
  const [showAgents, setShowAgents] = useState(false);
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
  const [showMembers, setShowMembers] = useState(false);
  const [assignmentConfirmed, setAssignmentConfirmed] = useState(false);
  const [initialized, setInitialized] = useState(false);

  // ─── Rule editor state ────────────────────────────────────────
  type DialogStep = "form" | "rule-editor" | "review";
  const [dialogStep, setDialogStep] = useState<DialogStep>("form");
  // What the pending save adds, shown for review before it goes through. The
  // save commits the grants that were reviewed, not the form as it stands
  // when the review is confirmed.
  const [review, setReview] = useState<{
    grants: SdkRoleGrant[];
    credentials: CredentialRule[];
    credentialChanges: CredentialChangeLine[];
    added: AddedPermission[];
    removedKinds: Disposition[];
    newHolders: NewHolders | null;
    confirmed: boolean;
  } | null>(null);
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
  const catalogue = useMemo(
    () => scopeCatalogue(scopeDefinitions),
    [scopeDefinitions],
  );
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
  // The server whose credentials the credentials table is narrowed to, after
  // its cell in the server grid was clicked.
  const [credentialServer, setCredentialServer] = useState<{
    id: string;
    name: string;
  } | null>(null);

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
      // The review step is done with once the save lands, whether the
      // editor closes or stays open on its page.
      setReview(null);
      setDialogStep("form");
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
        if (allStored) toast.success("Role saved");
        return;
      }
      if (allStored) handleClose();
    },
  });

  const isMutating = createRole.isPending || updateRole.isPending;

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
      grants,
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
    if (template === null && Object.keys(grants).length > 0) {
      setPendingTemplate(next);
      return;
    }
    applyTemplate(next);
  };

  const applyTemplate = (next: RoleTemplate) => {
    const previous = templates.find((t) => t.key === template);
    setAssignmentConfirmed(false);
    setGrants(next.grants());
    setTemplate(next.key);
    setMatrixEpoch((epoch) => epoch + 1);
    // A name the person typed stays; one a template put there follows it.
    if (name.trim() === "" || name === previous?.name) setName(next.name);
  };

  // Every deny the role stores, counted for the footer: a deny set far up
  // the page is still in view where the role is saved.
  const denyCount = useMemo(() => {
    const views = mcpRowViews(mcpInventory.groups, projectList);
    return roleDenies(
      grants,
      mcpInventory.settled ? views.map((v) => v.row) : null,
      platformAreas(userVisibleScopeDefinitions),
      viewOnlyRows(views),
    ).length;
  }, [grants, mcpInventory, projectList, userVisibleScopeDefinitions]);

  const mcpDenyUncounted =
    !mcpInventory.settled &&
    ["mcp:connect", "mcp:read", "mcp:write"].some((scope) =>
      (grants[scope]?.rules ?? []).some((rule) => rule.effect === "deny"),
    );

  const credentialsChanged =
    credentialRulesKey(credentialRules) !==
    credentialRulesKey(savedCredentialRules);
  const sameSet = (a: Set<string>, b: Set<string>) =>
    a.size === b.size && [...a].every((id) => b.has(id));
  // Whether an existing role differs from what is stored, so it can be put
  // back in one step.
  const canReset =
    isEditing &&
    initialized &&
    (name !== initialName ||
      description !== initialDescription ||
      grantKeysStringFn(grants) !== grantKeysStringFn(initialGrants) ||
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
            // Editing existing rule — replace in place
            const originalRule = grant.rules[editingRuleIndex];
            rules[editingRuleIndex] = draftRule;
            // Allow changed: clear exceptions scoped to the old allow.
            const toSortedJSON = (s: Selector[] | null | undefined) =>
              JSON.stringify(
                [...(s ?? [])].sort((a, b) =>
                  JSON.stringify(a).localeCompare(JSON.stringify(b)),
                ),
              );
            if (
              draftRule.effect === "allow" &&
              toSortedJSON(originalRule?.selectors) !==
                toSortedJSON(draftRule.selectors)
            ) {
              rules = rules.filter((r) => r.effect !== "deny");
            }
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

  const removeRule = (scopeSlug: string, ruleIndex: number) => {
    updateGrants((prev) => {
      const grant = prev[scopeSlug];
      if (!grant) return prev;
      const result = applyRemoveRule(grant, ruleIndex);
      const next = { ...prev };
      if (result === null) {
        delete next[scopeSlug];
      } else {
        next[scopeSlug] = result;
      }
      return next;
    });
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
    () => (scopeDefinitions ? sdkGrantsFromForm(grants, scopeDefinitions) : []),
    [grants, scopeDefinitions],
  );

  // A review is of the grants as they were when it opened. The form follows
  // the role as it is read again, so if the grants change while the review is
  // open, what was reviewed is no longer what would be saved: the review
  // closes, and the next save opens a fresh one.
  if (
    review &&
    dialogStep === "review" &&
    (JSON.stringify(pendingGrants) !== JSON.stringify(review.grants) ||
      credentialRulesKey(credentialRules) !==
        credentialRulesKey(review.credentials))
  ) {
    setReview(null);
    setDialogStep("form");
  }

  // A save that adds a permission, or adds holders to a role that grants
  // sensitive access, goes through the review step first; the confirmation
  // there is required only when something sensitive is among what it gives.
  const handleSubmit = () => {
    if (!scopeDefinitions) return;

    if (dialogStep === "review") {
      if (review) commitSave(review.grants, review.credentials);
      return;
    }

    const sdkGrants = pendingGrants;
    let addGrants = sdkGrants;
    let removedKinds: Disposition[] = [];
    let newHolders: NewHolders | null = null;
    if (isEditing) {
      const changes = diffGrants(
        sdkGrantsFromForm(storedGrants ?? {}, scopeDefinitions),
        sdkGrants,
      );
      // Lifting an exception gives the permission back where it applied,
      // so it is reviewed like an addition.
      addGrants = [
        ...changes.addGrants,
        ...liftedExceptions(changes.removeGrants, sdkGrants, catalogue),
      ];
      removedKinds = removedToolKindRules(changes.removeGrants, sdkGrants);
      // Whoever the save adds to the role gains everything it grants, as
      // the save leaves it. A new role's grants are all additions already.
      const members = [...selectedMembers].filter(
        (id) => !initialMembers.has(id),
      ).length;
      const agents = [...selectedAgents].filter(
        (id) => !initialAgents.has(id),
      ).length;
      if (members + agents > 0) {
        const sensitive = addedPermissions(sdkGrants, catalogue).filter(
          (p) => p.sensitive,
        );
        if (sensitive.length > 0) newHolders = { members, agents, sensitive };
      }
    }
    const added = addedPermissions(addGrants, catalogue);
    const credentialChanges = credentialChangeLines(
      credentialRulesFromRole(editingRole ?? undefined),
      credentialRules,
      new Map((authClients.data ?? []).map((c) => [c.id, c])),
      new Map(projectList.map((p) => [p.id, p.name])),
    );
    // A credential change that gives access is reviewed like a permission.
    const credentialsGiven = credentialChangesGiveAccess(
      credentialRulesFromRole(editingRole ?? undefined),
      credentialRules,
      authClients.data ?? [],
    );
    if (
      added.length > 0 ||
      removedKinds.length > 0 ||
      newHolders ||
      credentialsGiven
    ) {
      setReview({
        grants: sdkGrants,
        credentials: credentialRules,
        credentialChanges,
        added,
        removedKinds,
        newHolders,
        confirmed: false,
      });
      setDialogStep("review");
      return;
    }
    commitSave(sdkGrants, credentialRules);
  };

  const needsReviewConfirmation =
    !!review && reviewNeedsConfirmation(review.added, review.newHolders);
  const holdersNote = editingRole
    ? `${editingRole.memberCount} ${editingRole.memberCount === 1 ? "member holds" : "members hold"} this role today.`
    : selectedMembers.size > 0
      ? `It will be assigned to ${selectedMembers.size} ${selectedMembers.size === 1 ? "member" : "members"}.`
      : undefined;

  const closeReview = () => {
    setReview(null);
    setDialogStep("form");
  };

  const commitSave = (
    sdkGrants: SdkRoleGrant[],
    credentials: CredentialRule[],
  ) => {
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
        formGrants: grants,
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
    setCredentialServer(null);
    setSelectedMembers(new Set());
    setInitialMembers(new Set());
    setSelectedAgents(new Set());
    setInitialAgents(new Set());
    setShowAgents(false);
    setInitialName("");
    setInitialDescription("");
    setInitialGrants({});
    setShowMembers(false);
    setTemplate("blank");
    setAssignmentConfirmed(false);
    setInitialized(false);
    setDialogStep("form");
    setReview(null);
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
                  {editingRuleIndex >= 0 ? "Edit" : "Create"}{" "}
                  {draftRule?.effect === "allow" ? "allow" : "exception"} rule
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
              {draftRule.effect === "allow"
                ? "Choose which resources this role can access. Start broad — you can add exceptions later to restrict specific items."
                : "Exclude specific resources that the allow rule would otherwise permit."}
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
              "w-full shrink-0 space-y-4 overflow-y-auto",
              // On a page the surrounding layout already sets the gutter;
              // adding the sheet's would indent the form past the title.
              isPage ? "pt-2" : "px-4 pt-3",
            )}
          >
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

            {!isEditing && (
              <RoleTemplatePicker
                templates={templates}
                selected={template}
                onPick={pickTemplate}
              />
            )}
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

            {/* ─── Permissions ─── */}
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
              memberCount={selectedMembers.size}
              onEditRule={openRuleEditor}
              onRemoveRule={removeRule}
              credentials={{
                rules: credentialRules,
                clients: authClients.data ?? null,
                onShow: (server) => {
                  setCredentialServer(server);
                  document
                    .getElementById(CREDENTIALS_SECTION_ID)
                    ?.scrollIntoView({ behavior: "smooth", block: "start" });
                },
              }}
            />
            <CredentialAccessTable
              holder="role"
              sectionId={CREDENTIALS_SECTION_ID}
              rules={credentialRules}
              onChange={(next) => {
                setAssignmentConfirmed(false);
                setCredentialRules(next);
              }}
              clients={authClients.data ?? null}
              clientsError={authClients.isError}
              onRetry={() => void authClients.refetch()}
              projects={projectList}
              serverFilter={credentialServer}
              onClearServerFilter={() => setCredentialServer(null)}
              disabled={isEditing && !initialized}
            />

            {/* ─── Who holds the role ───────────────────────────────
                Under directory sync the directory decides, so the editor
                shows the groups and attributes that give the role out in
                place of a member picker. */}
            {!hideAssignments && organization.scimEnabled && (
              <RoleDirectorySources role={editingRole ?? undefined} />
            )}
            {!hideAssignments && !organization.scimEnabled && (
              <div className="border-border border-t pt-4">
                <button
                  type="button"
                  onClick={() => setShowMembers(!showMembers)}
                  className="flex w-full items-center gap-1 text-left"
                >
                  <ChevronRight
                    className={cn(
                      "h-4 w-4 transition-transform",
                      showMembers && "rotate-90",
                    )}
                  />
                  <Text variant="body" className="font-medium">
                    Assign Members
                  </Text>
                  <Text variant="body" className="text-muted-foreground ml-1">
                    {`(optional, ${selectedMembers.size} selected)`}
                  </Text>
                </button>

                {showMembers && (
                  <div className="border-border divide-border divide-y border mt-3">
                    {/* Select-all header */}
                    {(() => {
                      const selectableMembers = getSelectableMembers(
                        members,
                        isEditing,
                        editingRole?.id,
                      );
                      const allSelected =
                        selectableMembers.length > 0 &&
                        selectableMembers.every((m) =>
                          selectedMembers.has(m.id),
                        );
                      const someSelected =
                        !allSelected &&
                        selectableMembers.some((m) =>
                          selectedMembers.has(m.id),
                        );
                      return (
                        <label className="bg-muted/60 flex cursor-pointer items-center gap-3 px-3 py-2">
                          <Checkbox
                            checked={
                              allSelected
                                ? true
                                : someSelected
                                  ? "indeterminate"
                                  : false
                            }
                            onCheckedChange={() => toggleAllMembers()}
                          />
                          <Text
                            variant="body"
                            className="text-muted-foreground text-sm font-medium"
                          >
                            Select all
                          </Text>
                        </label>
                      );
                    })()}
                    {members.map((member) => {
                      const alreadyHasRole = isMemberLockedToRole(
                        isEditing,
                        editingRole?.id,
                        member.roleIds,
                      );
                      return (
                        <label
                          key={member.id}
                          className={cn(
                            "hover:bg-muted/50 flex cursor-pointer items-center gap-3 px-3 py-2.5",
                            alreadyHasRole && "cursor-default opacity-50",
                          )}
                        >
                          <Checkbox
                            checked={
                              alreadyHasRole || selectedMembers.has(member.id)
                            }
                            disabled={alreadyHasRole}
                            onCheckedChange={() => {
                              void (!alreadyHasRole && toggleMember(member.id));
                            }}
                          />
                          <Avatar className="h-7 w-7">
                            {member.photoUrl && (
                              <AvatarImage
                                src={member.photoUrl}
                                alt={member.name}
                              />
                            )}
                            <AvatarFallback className="text-xs">
                              {member.name
                                .split(" ")
                                .map((n) => n[0])
                                .join("")
                                .toUpperCase()
                                .slice(0, 2)}
                            </AvatarFallback>
                          </Avatar>
                          <div className="min-w-0 flex-1 space-y-0.5">
                            <Text
                              variant="body"
                              className="text-sm font-medium"
                            >
                              {member.name}
                            </Text>
                            <Text
                              variant="body"
                              className="text-muted-foreground text-xs"
                            >
                              {member.email}
                            </Text>
                          </div>
                        </label>
                      );
                    })}
                  </div>
                )}
              </div>
            )}

            {/* ─── Assign Agents ─────────────────────────────────────
                Not gated on SCIM: a directory syncs people, never agents,
                so this is the only place an agent's roles are decided. */}
            {!hideAssignments && (
              <div className="border-border border-t pt-4">
                <button
                  type="button"
                  onClick={() => setShowAgents(!showAgents)}
                  className="flex w-full items-center gap-1 text-left"
                >
                  <ChevronRight
                    className={cn(
                      "h-4 w-4 transition-transform",
                      showAgents && "rotate-90",
                    )}
                  />
                  <Text variant="body" className="font-medium">
                    Assign Agents
                  </Text>
                  <Text variant="body" className="text-muted-foreground ml-1">
                    (optional, {selectedAgents.size} selected)
                  </Text>
                </button>

                {showAgents && (
                  <div className="border-border divide-border mt-3 divide-y border">
                    {agents.length === 0 ? (
                      <div className="px-3 py-6 text-center">
                        <Text muted small>
                          No agents in this organization yet.
                        </Text>
                      </div>
                    ) : (
                      agents.map((agent) => (
                        <label
                          key={agent.id}
                          className="hover:bg-muted/50 flex cursor-pointer items-center gap-3 px-3 py-2.5"
                        >
                          <Checkbox
                            checked={selectedAgents.has(agent.id)}
                            onCheckedChange={() => toggleAgent(agent.id)}
                          />
                          <Avatar className="h-7 w-7">
                            <AvatarFallback className="text-xs">
                              <Bot className="h-3.5 w-3.5" />
                            </AvatarFallback>
                          </Avatar>
                          <div className="min-w-0 flex-1 space-y-0.5">
                            <Text
                              variant="body"
                              className="text-sm font-medium"
                            >
                              {agent.name}
                            </Text>
                            <Text
                              variant="body"
                              className="text-muted-foreground text-xs"
                            >
                              {agent.lifecycle === "active"
                                ? "Agent"
                                : `Agent \u00b7 ${agent.lifecycle}`}
                            </Text>
                          </div>
                        </label>
                      ))
                    )}
                  </div>
                )}
              </div>
            )}
          </div>

          {/* ─── Panel 2: Rule editor ─── */}
          {/* In a sheet it slides in as a second step. On a page there is no
              second step to slide to, so the same content opens as a modal
              over the row it belongs to. */}
          <RuleEditorFrame
            isPage={isPage}
            open={dialogStep === "rule-editor"}
            title={`${editingRuleIndex >= 0 ? "Edit" : "Create"} ${
              draftRule?.effect === "allow" ? "allow" : "exception"
            } rule`}
            description={
              draftRule?.effect === "allow"
                ? "Choose which resources this role can access. Start broad — you can add exceptions later to restrict specific items."
                : "Exclude specific resources that the allow rule would otherwise permit."
            }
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
                    draftRule.effect === "deny" ? denyAllowedPanels : undefined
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

      {/* The review step is a modal over the form in both presentations, so
          the form's footer stays where it is underneath. */}
      <Dialog
        open={dialogStep === "review"}
        onOpenChange={(open) => {
          if (!open) closeReview();
        }}
      >
        <Dialog.Content className="sm:max-w-lg">
          <Dialog.Header>
            <Dialog.Title>
              Review changes to &ldquo;{name.trim() || "this role"}&rdquo;
            </Dialog.Title>
            <Dialog.Description>
              {review && review.added.length > 0
                ? "These permissions are added when the role is saved."
                : review && review.removedKinds.length > 0
                  ? "These tool kind rules are removed when the role is saved."
                  : review && review.credentialChanges.length > 0
                    ? "These credential changes apply when the role is saved."
                    : "The members and agents added to this role gain its sensitive permissions when it is saved."}
            </Dialog.Description>
          </Dialog.Header>
          {review && (
            <ReviewGrantsStep
              added={review.added}
              removedKinds={review.removedKinds}
              credentialChanges={review.credentialChanges}
              newHolders={review.newHolders}
              holdersNote={holdersNote}
              confirmed={review.confirmed}
              onConfirmedChange={(confirmed) =>
                setReview({ ...review, confirmed })
              }
            />
          )}
          <Dialog.Footer>
            <Button variant="secondary" onClick={closeReview}>
              Back
            </Button>
            <Button
              onClick={handleSubmit}
              disabled={
                isMutating ||
                !review ||
                (needsReviewConfirmation && !review.confirmed)
              }
            >
              {isMutating && (
                <Button.LeftIcon>
                  <Spinner className="mr-0" />
                </Button.LeftIcon>
              )}
              <Button.Text>
                {isMutating
                  ? isEditing
                    ? "Saving…"
                    : "Creating…"
                  : isEditing
                    ? "Save role"
                    : "Create role"}
              </Button.Text>
            </Button>
          </Dialog.Footer>
        </Dialog.Content>
      </Dialog>

      {(dialogStep !== "rule-editor" || isPage) && (
        <Footer
          // On a page the bar stays in view while the role scrolls under
          // it, so the denies it counts and Save are always at hand.
          className={cn(
            "border-border flex-col border-t",
            isPage && "bg-card sticky bottom-0 z-10 mt-6 py-3",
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
                Failed to load permissions, so the role can't be saved yet.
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
          <div className="flex flex-wrap items-center justify-end gap-2 self-stretch">
            {(denyCount > 0 || mcpDenyUncounted) && (
              <span className="text-destructive mr-auto flex items-center gap-2 text-sm">
                <Ban aria-hidden="true" className="size-4" />
                {/* Until the servers are listed the MCP denies cannot be
                    told apart, so no number is better than a low one. */}
                {mcpDenyUncounted
                  ? "Explicit denies"
                  : denyCountLabel(denyCount)}{" "}
                · overrides every other grant
              </span>
            )}
            {canReset && (
              <Button variant="tertiary" onClick={resetToSaved}>
                Reset
              </Button>
            )}
            <Button variant="secondary" onClick={handleClose}>
              Cancel
            </Button>
            <Button onClick={handleSubmit} disabled={saveDisabled}>
              {isMutating && (
                <Button.LeftIcon>
                  <Spinner className="mr-0" />
                </Button.LeftIcon>
              )}
              <Button.Text>
                {isMutating
                  ? isEditing
                    ? "Saving\u2026"
                    : "Creating\u2026"
                  : isEditing
                    ? "Save Changes"
                    : "Create Role"}
              </Button.Text>
            </Button>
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
