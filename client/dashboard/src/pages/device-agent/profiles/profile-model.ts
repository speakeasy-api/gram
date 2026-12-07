import type { DeviceProfile } from "@gram/client/models/components/deviceprofile.js";
import type { DeviceProfileConfiguration } from "@gram/client/models/components/deviceprofileconfiguration.js";
import type { DirectoryGroupOption } from "@gram/client/models/components/directorygroupoption.js";
import type { AccessMember } from "@gram/client/models/components/accessmember.js";
import type { Role } from "@gram/client/models/components/role.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { describeApiError } from "@/lib/api-error";

// Audiences are principal URNs, in the form plugin assignments use.
const EVERYONE = "*";
// Every member of the organization: matches the same people as Everyone on
// a device, so it is a catch-all too.
const ALL_MEMBERS = "user:all";
const EMAIL_PREFIX = "email:";
const USER_PREFIX = "user:";
const ROLE_PREFIX = "role:";
const GROUP_PREFIX = "directory_group:";
const ATTRIBUTE_PREFIX = "directory_attribute:";

export type LookupStatus = "ready" | "pending" | "error";

export type AudienceLookups = {
  roles: Role[];
  members: AccessMember[];
  groups: DirectoryGroupOption[];
  // Per list. A list still loading, or that failed, cannot say a role,
  // member or group is gone, so its audiences are not labeled as removed.
  // Missing means ready.
  status?: Partial<Record<"roles" | "members" | "groups", LookupStatus>>;
};

// isCatchAll reports whether an audience matches every person, so a rule for
// it belongs at the bottom of the list.
export function isCatchAll(urn: string): boolean {
  return urn === EVERYONE || urn === ALL_MEMBERS;
}

// missingLabel names an audience its list does not include: gone when the
// list loaded, otherwise loading or unavailable.
function missingLabel(status: LookupStatus | undefined, gone: string): string {
  if (status === "pending") return "Loading…";
  if (status === "error") return "Couldn't load name";
  return gone;
}

export function emailPrincipal(email: string): string {
  return `${EMAIL_PREFIX}${email.trim().toLowerCase()}`;
}

function decodeSegment(segment: string): string {
  try {
    const padded = segment.replace(/-/g, "+").replace(/_/g, "/");
    const binary = atob(padded + "=".repeat((4 - (padded.length % 4)) % 4));
    // The server base64url-encodes UTF-8 bytes; atob yields one char per byte.
    const bytes = Uint8Array.from(binary, (char) => char.charCodeAt(0));
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    return segment;
  }
}

// describeAudience names an audience the way the rules table shows it:
// "Everyone", "Person · sam@example.com", "Role · Dev", "Group · Data
// Platform". An audience whose role, member or group is gone keeps its kind
// and says so, rather than showing an id.
export function describeAudience(
  urn: string,
  lookups: AudienceLookups,
): string {
  if (urn === EVERYONE) return "Everyone";
  if (urn === ALL_MEMBERS) return "All members";
  if (urn.startsWith(EMAIL_PREFIX)) {
    return `Person · ${urn.slice(EMAIL_PREFIX.length)}`;
  }
  if (urn.startsWith(USER_PREFIX)) {
    const member = lookups.members.find((m) => m.principalUrn === urn);
    return `Person · ${member?.email || member?.name || missingLabel(lookups.status?.members, "Former member")}`;
  }
  if (urn.startsWith(GROUP_PREFIX)) {
    const id = urn.slice(GROUP_PREFIX.length);
    const group = lookups.groups.find((g) => g.id === id);
    return `Group · ${group?.name ?? missingLabel(lookups.status?.groups, "Removed group")}`;
  }
  if (urn.startsWith(ATTRIBUTE_PREFIX)) {
    const [key = "", value = ""] = urn
      .slice(ATTRIBUTE_PREFIX.length)
      .split(":")
      .map(decodeSegment);
    return `Attribute · ${key} = ${value}`;
  }
  if (urn.startsWith(ROLE_PREFIX)) {
    const role = lookups.roles.find((r) => r.principalUrn === urn);
    return `Role · ${role?.name ?? missingLabel(lookups.status?.roles, "Removed role")}`;
  }
  return "Unknown audience";
}

// sortProfiles lists Default first, then the rest by name.
export function sortProfiles(profiles: DeviceProfile[]): DeviceProfile[] {
  return [...profiles].sort((a, b) => {
    const aDefault = a.name === "Default";
    const bDefault = b.name === "Default";
    if (aDefault !== bDefault) return aDefault ? -1 : 1;
    return a.name.localeCompare(b.name);
  });
}

const LAYER_LABELS: Record<string, string> = {
  user: "User",
  managed: "Managed",
};

export function layerLabel(layer: string): string {
  return LAYER_LABELS[layer] ?? layer;
}

export const HARNESS_LABELS: Record<string, string> = {
  claude_code: "Claude Code",
};

export function harnessLabel(harness: string): string {
  return HARNESS_LABELS[harness] ?? harness;
}

export type Provider = "bedrock" | "vertex" | "gateway";

export const PROVIDER_LABELS: Record<Provider, string> = {
  bedrock: "Amazon Bedrock",
  vertex: "Google Vertex AI",
  gateway: "Gateway",
};

export const CONFIGURATION_LABELS = {
  inference_endpoint: "Inference endpoint",
  hard_coded_config: "Custom config",
} as const;

export type ConfigurationType = keyof typeof CONFIGURATION_LABELS;

export const CONFIGURATION_TYPES: ConfigurationType[] = [
  "inference_endpoint",
  "hard_coded_config",
];

function stringField(body: Record<string, unknown>, key: string): string {
  const value = body[key];
  return typeof value === "string" ? value : "";
}

function modelsField(body: Record<string, unknown>): {
  main: string;
  fast: string;
} {
  const models = body.models;
  if (typeof models !== "object" || models === null) {
    return { main: "", fast: "" };
  }
  const record = models as Record<string, unknown>;
  return {
    main: typeof record.main === "string" ? record.main : "",
    fast: typeof record.fast === "string" ? record.fast : "",
  };
}

function isProvider(value: string): value is Provider {
  return value === "bedrock" || value === "vertex" || value === "gateway";
}

export type SummaryRow = { label: string; value: string; mono?: boolean };

// summarizeProfile lists what a profile card shows: its layer, each
// configuration's values, and its harnesses.
export function summarizeProfile(profile: DeviceProfile): SummaryRow[] {
  const rows: SummaryRow[] = [
    { label: "Layer", value: layerLabel(profile.layer) },
  ];
  for (const configuration of profile.configurations) {
    const body = configuration.body;
    if (configuration.type === "inference_endpoint") {
      const provider = stringField(body, "provider");
      rows.push({
        label: "Provider",
        value: isProvider(provider) ? PROVIDER_LABELS[provider] : provider,
      });
      const region = stringField(body, "region");
      if (region) rows.push({ label: "Region", value: region });
      const awsProfile = stringField(body, "aws_profile");
      if (awsProfile) {
        rows.push({ label: "AWS profile", value: awsProfile, mono: true });
      }
      const project = stringField(body, "vertex_project_id");
      if (project) {
        rows.push({ label: "GCP project", value: project, mono: true });
      }
      const baseURL = stringField(body, "base_url");
      if (baseURL) rows.push({ label: "Base URL", value: baseURL, mono: true });
      const models = modelsField(body);
      const pinned = [
        models.main ? "Main" : "",
        models.fast ? "Fast" : "",
      ].filter(Boolean);
      if (pinned.length > 0) {
        rows.push({ label: "Models", value: `${pinned.join(", ")} pinned` });
      }
    } else if (configuration.type === "hard_coded_config") {
      rows.push({
        label: "Custom",
        value: Object.keys(body).sort().join(", ") || "Nothing",
        mono: true,
      });
    }
  }
  rows.push({
    label: "Harnesses",
    value: profile.harnesses.map(harnessLabel).join(", ") || "None",
  });
  return rows;
}

// --- Editor draft ---

export type InferenceDraft = {
  provider: Provider;
  region: string;
  awsProfile: string;
  vertexProjectId: string;
  baseURL: string;
  mainModel: string;
  fastModel: string;
};

export type ProfileDraft = {
  name: string;
  layer: "user" | "managed";
  harnesses: string[];
  inference: InferenceDraft | null;
  hardCoded: string | null;
};

export const EMPTY_INFERENCE: InferenceDraft = {
  provider: "bedrock",
  region: "",
  awsProfile: "",
  vertexProjectId: "",
  baseURL: "",
  mainModel: "",
  fastModel: "",
};

export const EMPTY_HARD_CODED = "{\n  \n}";

export const NEW_PROFILE_DRAFT: ProfileDraft = {
  name: "",
  layer: "user",
  harnesses: ["claude_code"],
  inference: null,
  hardCoded: null,
};

export function draftFromProfile(profile: DeviceProfile): ProfileDraft {
  const draft: ProfileDraft = {
    name: profile.name,
    layer: profile.layer === "managed" ? "managed" : "user",
    harnesses: [...profile.harnesses],
    inference: null,
    hardCoded: null,
  };
  for (const configuration of profile.configurations) {
    const body = configuration.body;
    if (configuration.type === "inference_endpoint") {
      const provider = stringField(body, "provider");
      const models = modelsField(body);
      draft.inference = {
        provider: isProvider(provider) ? provider : "bedrock",
        region: stringField(body, "region"),
        awsProfile: stringField(body, "aws_profile"),
        vertexProjectId: stringField(body, "vertex_project_id"),
        baseURL: stringField(body, "base_url"),
        mainModel: models.main,
        fastModel: models.fast,
      };
    } else if (configuration.type === "hard_coded_config") {
      draft.hardCoded = JSON.stringify(body, null, 2);
    }
  }
  return draft;
}

// inferenceBody keeps only the fields the chosen provider uses, so switching
// provider never saves a stale region or project.
function inferenceBody(draft: InferenceDraft): Record<string, unknown> {
  const body: Record<string, unknown> = { provider: draft.provider };
  const set = (key: string, value: string) => {
    if (value.trim()) body[key] = value.trim();
  };
  if (draft.provider !== "gateway") set("region", draft.region);
  if (draft.provider === "bedrock") set("aws_profile", draft.awsProfile);
  if (draft.provider === "vertex") {
    set("vertex_project_id", draft.vertexProjectId);
  }
  set("base_url", draft.baseURL);
  const models: Record<string, string> = {};
  if (draft.mainModel.trim()) models.main = draft.mainModel.trim();
  if (draft.fastModel.trim()) models.fast = draft.fastModel.trim();
  if (Object.keys(models).length > 0) body.models = models;
  return body;
}

export type HardCodedParse =
  | { ok: true; body: Record<string, unknown> }
  | { ok: false; error: string };

export function parseHardCoded(text: string): HardCodedParse {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return { ok: false, error: "Not valid JSON" };
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    return { ok: false, error: "Must be a JSON object" };
  }
  return { ok: true, body: parsed as Record<string, unknown> };
}

// draftConfigurations turns the draft into the API's configurations, or
// returns the custom config's parse error.
export function draftConfigurations(
  draft: ProfileDraft,
):
  | { ok: true; configurations: DeviceProfileConfiguration[] }
  | { ok: false; error: string } {
  const configurations: DeviceProfileConfiguration[] = [];
  if (draft.inference) {
    configurations.push({
      type: "inference_endpoint",
      body: inferenceBody(draft.inference),
    });
  }
  if (draft.hardCoded !== null) {
    const parsed = parseHardCoded(draft.hardCoded);
    if (!parsed.ok) return parsed;
    configurations.push({ type: "hard_coded_config", body: parsed.body });
  }
  return { ok: true, configurations };
}

// --- Rules ---

export type RuleInput = { principalUrn: string; profileId: string };

export function toInputs(rules: RuleInput[]): RuleInput[] {
  return rules.map((rule) => ({
    principalUrn: rule.principalUrn,
    profileId: rule.profileId,
  }));
}

export function moveItem<T>(items: T[], from: number, to: number): T[] {
  const next = [...items];
  const [item] = next.splice(from, 1);
  if (item !== undefined) next.splice(to, 0, item);
  return next;
}

// dropTarget turns a drag into a move: `insertAt` is the gap the drop line
// sits in (0 is above the first rule, n below the last). It returns the
// dragged rule's new index, or null when the drop leaves it where it is.
export function dropTarget(from: number, insertAt: number): number | null {
  const to = insertAt > from ? insertAt - 1 : insertAt;
  return to === from ? null : to;
}

// withNewRule puts a new rule above a trailing catch-all rule (Everyone or
// All members), so it is not shadowed by it.
export function withNewRule(rules: RuleInput[], rule: RuleInput): RuleInput[] {
  const last = rules[rules.length - 1];
  if (last && isCatchAll(last.principalUrn) && !isCatchAll(rule.principalUrn)) {
    return [...rules.slice(0, -1), rule, last];
  }
  return [...rules, rule];
}

// isVersionConflict tells the management API's stale-version 409 from its
// other 409s, such as a name already in use, by the message it sends
// (deviceprofiles requireVersion: "the profile changed since it was read").
export function isVersionConflict(error: unknown): boolean {
  return (
    error instanceof GramError &&
    error.statusCode === 409 &&
    describeApiError(error).message.includes("changed since it was read")
  );
}
