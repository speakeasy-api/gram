import { isKnownEnumValue } from "@/lib/enum";
import { WorkloadPlatformConstantVisibility } from "@gram/client/models/components/workloadplatformconstant.js";
import { WorkloadPlatformVariableTier } from "@gram/client/models/components/workloadplatformvariable.js";
import type { WorkloadAdmission } from "@gram/client/models/components/workloadadmission.js";
import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import type { WorkloadPlatform } from "@gram/client/models/components/workloadplatform.js";
import { useWorkloadPlatforms } from "@gram/client/react-query/workloadPlatforms.js";
import { useMemo } from "react";

/**
 * A platform's federation policy, as the server ships it.
 *
 * This is what an operator cannot be expected to know — the platform's issuer,
 * where it publishes its keys, the shape of its subjects — and what they must
 * supply themselves. The server validates tokens against it, so it stays the
 * server's. How a setup is explained is the dashboard's, and lives in the
 * instructions beside this file.
 */

interface CatalogConstant {
  value: string;
  visibility: WorkloadPlatformConstantVisibility;
}

/**
 * Something the operator supplies. A platform-tier variable is fixed once per
 * trusted platform; a rule-tier variable is supplied once per access rule.
 */
export interface CatalogVariable {
  key: string;
  tier: WorkloadPlatformVariableTier;
  label: string;
  help?: string;
  placeholder?: string;
  /** Anchored by the validator; a value must match it in full. */
  pattern?: string;
  patternMessage?: string;
}

/**
 * The subject an access rule matches, with `{key}` placeholders for rule-tier
 * variables. A wildcard template is a stem: the rule is the filled template
 * followed by `*`, and the template must end on a delimiter of the platform's
 * subject format so the stem cannot run into a neighboring value.
 */
interface SubjectTemplate {
  template: string;
  wildcard: boolean;
}

/** An access rule an entry offers in place of its default. */
interface SubjectAlternative extends SubjectTemplate {
  /** Identifies the choice; the values name it under SUBJECT_CHOICE. */
  key: string;
  label: string;
}

/** The rule an entry produces by default, and the others it offers. */
interface CatalogSubject extends SubjectTemplate {
  /** Names the default beside its alternatives. */
  label?: string;
  alternatives: SubjectAlternative[];
}

/**
 * The values key naming the subject alternative chosen, absent for the
 * default. Variable keys are snake_case, so a hyphenated one is never one.
 */
export const SUBJECT_CHOICE = "subject-choice";

export interface CatalogEntry {
  /** Permanent: written onto the rows this entry creates. */
  key: string;
  displayName: string;
  description: string;
  /** The platform's logo, a path on the dashboard's origin. */
  icon?: string;
  issuer: CatalogConstant;
  jwksUri: CatalogConstant;
  variables: CatalogVariable[];
  subject: CatalogSubject;
  /** A disabled entry stays listed so operators can see it is known. */
  enabled: boolean;
}

/** Unknown policy metadata stays visible, but cannot drive a guided setup. */
export function isSupportedCatalogEntry(entry: CatalogEntry): boolean {
  return (
    isKnownEnumValue(
      WorkloadPlatformConstantVisibility,
      entry.issuer.visibility,
    ) &&
    isKnownEnumValue(
      WorkloadPlatformConstantVisibility,
      entry.jwksUri.visibility,
    ) &&
    entry.variables.every((variable) =>
      isKnownEnumValue(WorkloadPlatformVariableTier, variable.tier),
    )
  );
}

/**
 * Values the server derives for the platform to be pointed at. The
 * instructions can place them but never compute them, so the console values an
 * operator copies are the ones the authorization server's metadata publishes.
 */
export type ComputedValueKey = "token_endpoint" | "issuer_url" | "mcp_host";

/** How long a fetched catalog is reused before it is read again. */
const CATALOG_STALE_TIME_MS = 10 * 60_000;

/**
 * The catalog the server ships. The server validates it; this reshapes.
 *
 * `enabled` is for a caller that may not need the catalog at all: reading it
 * is a workload-policy request, so a screen that never shows a platform
 * should not make one.
 */
export function useCatalogEntries(enabled = true): {
  entries: CatalogEntry[];
  isPending: boolean;
  isError: boolean;
  refetch: () => void;
} {
  const query = useWorkloadPlatforms({}, undefined, {
    enabled,
    throwOnError: false,
    // Embedded in the server binary, so it changes only with a deploy:
    // reopening Command K or the wizard should not fetch it again.
    staleTime: CATALOG_STALE_TIME_MS,
  });
  // Disabled means the caller may not read the catalog, so nothing cached from
  // before, entries or an error, is reported. A disabled query also stays
  // pending forever without loading anything.
  const entries = useMemo(
    () => (enabled ? (query.data?.platforms ?? []).map(toCatalogEntry) : []),
    [enabled, query.data],
  );
  return {
    entries,
    isPending: enabled && query.isPending,
    isError: enabled && query.isError,
    refetch: () => void query.refetch(),
  };
}

function toCatalogEntry(platform: WorkloadPlatform): CatalogEntry {
  return {
    key: platform.key,
    displayName: platform.displayName,
    description: platform.description,
    icon: optional(platform.icon),
    enabled: platform.enabled,
    issuer: platform.issuer,
    jwksUri: platform.jwksUri,
    variables: platform.variables.map((variable) => ({
      key: variable.key,
      tier: variable.tier,
      label: variable.label,
      help: optional(variable.help),
      placeholder: optional(variable.placeholder),
      pattern: optional(variable.pattern),
      patternMessage: optional(variable.patternMessage),
    })),
    // A server that predates alternatives does not send them.
    subject: {
      ...platform.subject,
      label: optional(platform.subject.label),
      alternatives: platform.subject.alternatives ?? [],
    },
  };
}

/** An empty string, which the server sends for an unset field, as absent. */
function optional(value: string): string | undefined {
  return value === "" ? undefined : value;
}

const PLACEHOLDER = /\{([a-z_][a-z0-9_]*)\}/g;

export type VariableValues = Record<string, string>;

/** Why a variable's value cannot be used, or null when it can. */
export function variableProblem(
  variable: CatalogVariable,
  value: string,
): string | null {
  const trimmed = value.trim();
  if (trimmed.length === 0) {
    return `Enter your ${variable.label}.`;
  }
  if (
    variable.pattern !== undefined &&
    !patternMatches(variable.pattern, trimmed)
  ) {
    return variable.patternMessage ?? `${variable.label} is not valid.`;
  }
  return null;
}

/**
 * Whether value matches pattern in full. A pattern this browser cannot compile
 * matches nothing, so the value reads as invalid rather than the step breaking.
 */
function patternMatches(pattern: string, value: string): boolean {
  try {
    return new RegExp(`^(?:${pattern})$`).test(value);
  } catch {
    return false;
  }
}

/**
 * The template with each `{key}` replaced by its trimmed value, or null while
 * any placeholder's value is missing or invalid.
 */
function fillTemplate(
  entry: CatalogEntry,
  template: string,
  values: VariableValues,
): string | null {
  let complete = true;
  const filled = template.replace(PLACEHOLDER, (_, key: string) => {
    const variable = entry.variables.find((v) => v.key === key);
    const value = values[key] ?? "";
    if (variable === undefined || variableProblem(variable, value) !== null) {
      complete = false;
      return "";
    }
    return value.trim();
  });
  return complete ? filled : null;
}

export interface SubjectRule {
  subject: string;
  matchKind: "exact" | "wildcard";
}

/**
 * The subject alternative these values choose, or the entry's default when
 * they choose none. Null for one the entry does not offer: falling back to
 * the default would quietly widen the rule.
 */
function chosenSubject(
  entry: CatalogEntry,
  values: VariableValues,
): SubjectTemplate | null {
  const key = values[SUBJECT_CHOICE];
  if (!key) return entry.subject;
  return (
    entry.subject.alternatives.find((choice) => choice.key === key) ?? null
  );
}

/**
 * The access rule an entry's chosen subject template produces for these
 * values. Only the chosen template's variables need values.
 */
export function subjectRule(
  entry: CatalogEntry,
  values: VariableValues,
): SubjectRule | null {
  const subject = chosenSubject(entry, values);
  if (subject === null) return null;
  const filled = fillTemplate(entry, subject.template, values);
  if (filled === null) {
    return null;
  }
  if (subject.wildcard) {
    return { subject: `${filled}*`, matchKind: "wildcard" };
  }
  return { subject: filled, matchKind: "exact" };
}

/**
 * The access rule already admitting this rule under the issuer row and tier
 * it would be written at. The server keys a duplicate by that row, so the
 * setup says so before the operator gets that far.
 */
export function existingRule(
  issuerId: string,
  admissions: WorkloadAdmission[],
  rule: SubjectRule,
  projectId = "",
): WorkloadAdmission | undefined {
  return admissions.find(
    (admission) =>
      admission.workloadIssuerId === issuerId &&
      admission.subject === rule.subject &&
      admission.matchKind === rule.matchKind &&
      admission.projectId === projectId,
  );
}

/**
 * Says the access rule the operator's values produce already exists, naming
 * the values by their labels, such as "This Anthropic organization ID".
 */
export function duplicateRuleMessage(
  entry: CatalogEntry | undefined,
  platformName: string,
  agentName?: string,
): string {
  const labels = (entry?.variables ?? [])
    .filter((variable) => variable.tier === "rule")
    .map((variable) => variable.label);
  const what = labels.length === 1 ? `This ${labels[0]}` : "This access rule";
  const under = agentName === undefined ? "" : `, under ${agentName}`;
  return `${what} is already connected to ${platformName}${under}. Use a different one, or remove it from that agent first.`;
}

/**
 * The trusted platform an issuer URL corresponds to, if the organization
 * trusts it. Matched on the issuer URL, as admitting a subject is, until rows
 * carry the catalog key they were created from (AIM-374).
 */
export function connectedIssuer(
  issuer: string,
  issuers: WorkloadIssuer[],
): WorkloadIssuer | undefined {
  return issuers.find((candidate) => sameIssuer(candidate.issuer, issuer));
}

/**
 * Whether two issuer URLs name the same issuer as the server compares them:
 * scheme and host ignore case, a default port and trailing slashes are dropped.
 */
export function sameIssuer(a: string, b: string): boolean {
  return canonicalIssuer(a) === canonicalIssuer(b);
}

/**
 * The stored spellings an assertion carrying `presented` as iss resolves to,
 * as the server lists them: it never folds the stored URL, so a row spelled
 * any other way is not one that assertion reaches.
 */
export function issuerMatchCandidates(presented: string): string[] {
  const raw = presented.trim();
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return [raw];
  }
  const path = url.pathname.replace(/\/+$/, "");
  const canonical = `${url.protocol}//${url.host}${path}`;
  const spellings = [canonical, `${canonical}/`];
  const defaultPort = { "https:": "443", "http:": "80" }[url.protocol];
  if (url.port === "" && defaultPort !== undefined) {
    const withPort = `${url.protocol}//${url.host}:${defaultPort}${path}`;
    spellings.push(withPort, `${withPort}/`);
  }
  spellings.push(raw);
  return [...new Set(spellings)];
}

function canonicalIssuer(issuer: string): string {
  try {
    const url = new URL(issuer);
    return `${url.protocol}//${url.host}${url.pathname.replace(/\/+$/, "")}`;
  } catch {
    return issuer;
  }
}

/**
 * The values a filled template was made from, read back out of it, or null
 * when it was not made from this template. A placeholder reads up to the next
 * "/", or to the end when it ends the template, so a last segment such as a
 * branch may hold one. Each value it reads must then pass its variable's own
 * pattern, so text of the right shape but with values the catalog would
 * refuse, or split at the wrong delimiter, is not read as this entry's.
 * Passing checkPatterns as false skips that last check, for a caller that has
 * its own reason to trust the split.
 */
function readTemplate(
  entry: CatalogEntry,
  template: string,
  filled: string,
  checkPatterns = true,
): VariableValues | null {
  const keys: string[] = [];
  let source = "";
  let last = 0;
  for (const match of template.matchAll(PLACEHOLDER)) {
    const end = match.index + match[0].length;
    source +=
      escapeRegExp(template.slice(last, match.index)) +
      (end === template.length ? "(.+)" : "([^/]+)");
    keys.push(match[1] ?? "");
    last = end;
  }
  source += escapeRegExp(template.slice(last));
  const match = new RegExp(`^${source}$`).exec(filled);
  if (match === null) return null;
  const values = Object.fromEntries(
    keys.map((key, index) => [key, match[index + 1] ?? ""]),
  );
  const valid = keys.every((key) => {
    const variable = entry.variables.find((v) => v.key === key);
    return (
      variable !== undefined &&
      (!checkPatterns || variableProblem(variable, values[key] ?? "") === null)
    );
  });
  return valid ? values : null;
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/**
 * The variable values a rule was built from, read back out of it, with the
 * alternative it was made from under SUBJECT_CHOICE. Only choices of the
 * rule's own match kind are tried.
 *
 * Editing shows what the rule says, and the rule is all there is: the values
 * someone typed to make it are not stored anywhere else.
 *
 * A rule saved before its variable's pattern was tightened holds a value the
 * pattern now refuses. When no choice reads the rule in full, a template with
 * a single placeholder is read without the pattern check, so the saved value
 * is shown with the pattern's message instead of an empty field. One
 * placeholder has no delimiter to split at wrongly; a template with several
 * is still read only when every value passes.
 */
export function valuesFromSubject(
  entry: CatalogEntry,
  rule: { subject: string; matchKind: string },
): VariableValues {
  const { template, wildcard, alternatives } = entry.subject;
  const choices = [{ key: undefined, template, wildcard }, ...alternatives];
  const wildcardRule = rule.matchKind === "wildcard";
  const stem = wildcardRule ? rule.subject.replace(/\*$/, "") : rule.subject;
  for (const choice of choices) {
    if (choice.wildcard !== wildcardRule) continue;
    const values = readTemplate(entry, choice.template, stem);
    if (values === null) continue;
    return choice.key === undefined
      ? values
      : { ...values, [SUBJECT_CHOICE]: choice.key };
  }
  for (const choice of choices) {
    if (choice.wildcard !== wildcardRule) continue;
    if ([...choice.template.matchAll(PLACEHOLDER)].length !== 1) continue;
    const values = readTemplate(entry, choice.template, stem, false);
    if (values === null) continue;
    return choice.key === undefined
      ? values
      : { ...values, [SUBJECT_CHOICE]: choice.key };
  }
  return {};
}

/** The labels of the exact rules an entry offers, default first. */
export function exactRuleLabels(entry: CatalogEntry): string[] {
  const { label, wildcard, alternatives } = entry.subject;
  return [
    ...(!wildcard && label ? [label] : []),
    ...alternatives
      .filter((alternative) => !alternative.wildcard)
      .map((alternative) => alternative.label),
  ];
}

/**
 * Whether an entry's setup can make a rule for one exact workload, which an
 * issuer that refuses wildcard rules still accepts. Claude Tag's makes only
 * wildcards.
 */
export function offersExactRule(entry: CatalogEntry): boolean {
  return (
    !entry.subject.wildcard ||
    entry.subject.alternatives.some((choice) => !choice.wildcard)
  );
}

/**
 * Whether a wildcard rule is the entry's own whole-subject wildcard, the one
 * its setup offers first, rather than a narrower prefix someone saved under
 * the same issuer. The admission API checks only syntax, so a rule like
 * "…/agent/team-*" can sit under an issuer whose setup never makes one.
 */
export function isTemplateWildcard(
  entry: CatalogEntry,
  rule: { subject: string; matchKind: string },
): boolean {
  if (rule.matchKind !== "wildcard" || !entry.subject.wildcard) return false;
  const stem = rule.subject.replace(/\*$/, "");
  const values = readTemplate(entry, entry.subject.template, stem);
  if (values === null) return false;
  // Reading back trims each value, and the rule matches as written: a stray
  // space is a different prefix, so the values must rebuild it exactly.
  return fillTemplate(entry, entry.subject.template, values) === stem;
}

/**
 * The platform-tier values an issuer was built from, such as a cluster's
 * project, location and name. Empty for an entry whose issuer is a constant.
 */
export function valuesFromIssuer(
  entry: CatalogEntry,
  issuer: string,
): VariableValues {
  return readTemplate(entry, entry.issuer.value, issuer) ?? {};
}

/**
 * The catalog entry a trusted issuer came from. An entry whose issuer varies
 * per platform, such as one per cluster, produces many issuers, so the match
 * is on the template rather than on its text.
 */
export function catalogEntryForIssuer(
  entries: CatalogEntry[],
  issuer: string,
): CatalogEntry | undefined {
  return entries.find(
    (entry) => readTemplate(entry, entry.issuer.value, issuer) !== null,
  );
}

/**
 * The issuer and key URL these values make, or null while any platform-tier
 * value they need is missing or invalid. Identical to the entry's own for an
 * entry whose issuer is a constant.
 */
export function platformEndpoints(
  entry: CatalogEntry,
  values: VariableValues,
): { issuer: string; jwksUri: string } | null {
  const issuer = fillTemplate(entry, entry.issuer.value, values);
  const jwksUri = fillTemplate(entry, entry.jwksUri.value, values);
  if (issuer === null || jwksUri === null) return null;
  return { issuer, jwksUri };
}
