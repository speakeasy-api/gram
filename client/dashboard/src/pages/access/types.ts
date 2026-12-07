import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type {
  Disposition as SelectorDisposition,
  Selector,
} from "@gram/client/models/components/selector.js";

/** Derive role slug from name the same way the server does (conv.ToSlug + "org-" prefix). */
export function toRoleSlug(name: string): string {
  let slug = name
    .replace(/_/g, " ")
    .replace(/[^a-zA-Z0-9\s-]/g, "")
    .toLowerCase()
    .replace(/[-\s]+/g, "-")
    .replace(/^-|-$/g, "");
  if (!slug.startsWith("org-")) {
    slug = "org-" + slug;
  }
  return slug;
}

/** What kind of resource a scope protects. */
export type ResourceType =
  | "org"
  | "project"
  | "mcp"
  | "environment"
  | "skill"
  | "inference"
  | "assistant"
  | "risk_policy"
  | "chat"
  | "agent"
  | "workload"
  | "device_agent"
  | "mcp_auth_client";

type UnrestrictedResourceType =
  | "org"
  | "environment"
  | "chat"
  | "agent"
  | "workload"
  | "device_agent";

export function isUnrestrictedResourceType(
  resourceType: ResourceType,
): resourceType is UnrestrictedResourceType {
  return (
    resourceType === "org" ||
    resourceType === "environment" ||
    resourceType === "chat" ||
    resourceType === "agent" ||
    // The trust policy is configured for the organization as a whole; there is
    // no per-workload resource a grant could name.
    resourceType === "workload" ||
    resourceType === "device_agent"
  );
}

export function unrestrictedResourceLabel(resourceType: ResourceType): string {
  if (resourceType === "environment") return "All in project";
  if (resourceType === "chat") return "All sessions";
  if (resourceType === "agent") return "All agents";
  return "All";
}

export function isProjectSelectableResourceType(
  resourceType: ResourceType,
): boolean {
  return resourceType === "project" || resourceType === "skill";
}

/**
 * Resource types whose grants narrow to projects through the `projectId`
 * selector (`{ resourceId: "*", projectId }`) rather than storing the project
 * id as the resource id, or name one resource by its own id.
 */
export function isProjectFilteredResourceType(
  resourceType: ResourceType,
): resourceType is "assistant" | "inference" {
  return resourceType === "assistant" || resourceType === "inference";
}

/** Whether the role editor narrows this resource type by project. */
export function isProjectScopedResourceType(
  resourceType: ResourceType,
): boolean {
  return (
    isProjectSelectableResourceType(resourceType) ||
    isProjectFilteredResourceType(resourceType)
  );
}

/** The 4 MCP tool annotation hint keys. */
export type AnnotationHint =
  | "readOnlyHint"
  | "destructiveHint"
  | "idempotentHint"
  | "openWorldHint";

/** The tool-selection tabs in custom mode. */
export type CustomTab = "select" | "auto-groups";

/** Which panel the scope picker is displaying. Derived from selectors. */
export type ActivePanel = "all" | "projects" | "servers" | "tools";

/**
 * UI-only rule effect. "deny" means an exception rule in the dashboard and is
 * serialized as an allow grant on the corresponding exclusion scope.
 */
export type PolicyEffect = "allow" | "deny";

/** A single allow or exception rule within a scope grant. */
export interface ScopeRule {
  /** Unique identifier (React key + editing reference). */
  id: string;
  /** Whether this UI rule allows access or defines an exception. */
  effect: PolicyEffect;
  /** null = unrestricted (all resources); Selector[] = constrained. */
  selectors: Selector[] | null;
  /** Annotation hints for annotation-level rules (UI-only). */
  annotations?: AnnotationHint[];
  /** Which custom tab was last active when editing (UI-only). */
  customTab?: CustomTab;
}

/** A scope within a role, containing one or more allow/exception rules. */
export interface RoleGrant {
  scope: Scope;
  /** The set of allow and exception rules for this scope. */
  rules: ScopeRule[];
}

/** Maps annotation hint keys to disposition values stored in selectors.
 * Must match the backend constants in authz/selector.go. */
export const ANNOTATION_TO_DISPOSITION = {
  readOnlyHint: "read_only",
  destructiveHint: "destructive",
  idempotentHint: "idempotent",
  openWorldHint: "open_world",
} as const satisfies Record<AnnotationHint, SelectorDisposition>;

/** Reverse map: disposition value → annotation hint key. */
export const DISPOSITION_TO_ANNOTATION: Record<string, AnnotationHint> = {
  read_only: "readOnlyHint",
  destructive: "destructiveHint",
  idempotent: "idempotentHint",
  open_world: "openWorldHint",
};

export function isKnownResourceType(value: string): value is ResourceType {
  return [
    "org",
    "project",
    "mcp",
    "environment",
    "skill",
    "assistant",
    "inference",
    "risk_policy",
    "chat",
    "agent",
    "workload",
    "device_agent",
  ].includes(value);
}
