import type { RepairInferenceKeyRequestBody } from "@gram/admin-client/models/components/repairinferencekeyrequestbody";
import { GramError } from "@gram/admin-client/models/errors/gramerror";

import { redirectOnUnauthorized as startLoginRedirect } from "@/lib/adminAuth";

export { isRedirectingToLogin } from "@/lib/adminAuth";

// Speakeasy admin API client.
//
// This app is served from the same origin as the Speakeasy admin API (the admin
// Ingress puts both behind one host), so every path below is relative
// and the `gram_admin` session cookie rides along as a first-party cookie.
//
// Do NOT reintroduce a configurable base URL. The pages used to live in the
// Registry admin app on a different registrable domain, which made
// `gram_admin` a third-party cookie. Chrome and Safari block those, so every
// credentialed fetch came back 401 and the app looped through login forever.
// SameSite=None permits a cross-site cookie; it does not defeat third-party
// cookie blocking. Same-origin is the fix.

export class GramAdminError extends Error {
  status: number;
  body: unknown;
  constructor(status: number, body: unknown, message: string) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

// A 4xx body names what the operator has to fix, such as "at least one of
// account_type or whitelisted must be supplied". A 5xx body carries whatever
// verb phrase the handler passed to oops.E, such as "list organizations"
// (server/internal/admin/impl.go:343, surfaced by pp.go:83), which reads worse
// than the status line. So trust the body below 500 and nowhere else.
//
// Generated ServiceError puts that verb on Error.message for every status, so
// a 5xx from the SDK has to be rewritten to the status line the handwritten
// client already used.
export function errorMessage(e: unknown): string {
  if (
    e instanceof GramAdminError &&
    e.status < 500 &&
    e.body &&
    typeof e.body === "object"
  ) {
    const message = (e.body as { message?: unknown }).message;
    if (typeof message === "string" && message) return message;
  }
  if (e instanceof GramError && e.statusCode >= 500) {
    return `gram admin ${e.statusCode} ${e.rawResponse.statusText || "Internal Server Error"}`;
  }
  return e instanceof Error ? e.message : String(e);
}

export type QueryParams = Record<
  string,
  string | number | boolean | string[] | undefined
>;

// Values the admin API reads as unset. Boolean flags are opt-in.
//
// A cache key runs through this too, so the key and the request agree on what
// "unset" means. Without that, `{type: []}` and `{}` send one request and cache
// two entries.
export function omitUnset(params: QueryParams): QueryParams {
  return Object.fromEntries(
    Object.entries(params).filter(([, value]) => {
      if (Array.isArray(value)) return value.length > 0;
      return value !== undefined && value !== "" && value !== false;
    }),
  );
}

// An array becomes a repeated key (`type=free&type=pro`). Goa parses that into
// a slice; a comma-joined value would arrive as one string.
export function toSearchParams(params: QueryParams): URLSearchParams {
  const qs = new URLSearchParams();
  for (const [key, value] of Object.entries(omitUnset(params))) {
    if (Array.isArray(value)) {
      for (const item of value) qs.append(key, item);
    } else {
      qs.append(key, String(value));
    }
  }
  return qs;
}

async function gramAdminRequest(
  path: string,
  init: RequestInit | undefined,
  redirectOnUnauthorized: boolean,
): Promise<Response> {
  const url = path.startsWith("/") ? path : `/${path}`;
  // Accept is a default, not an override: a caller that sets its own wins.
  const headers = new Headers(init?.headers);
  if (!headers.has("Accept")) {
    headers.set("Accept", "application/json");
  }
  const res = await fetch(url, { ...init, headers });

  if (res.status === 401 && redirectOnUnauthorized) {
    // Top-level redirect into the OIDC flow. Interactive consent ensures the
    // provider returns a refresh token; without one the one-hour access token
    // would send the operator through login again on every expiry.
    //
    // return_to must stay a relative path. sanitizeReturnTo in
    // server/internal/admin/oauth.go keeps an absolute URL only when its origin
    // is listed in GRAM_ADMIN_ALLOWED_ORIGINS, which is empty by default, so an
    // absolute return_to silently loses the page the operator was on. The hash
    // is left out because the router keeps the whole route in the path and
    // query.
    startLoginRedirect(
      new GramAdminError(401, null, "redirecting to admin login"),
    );
  }

  if (!res.ok) {
    let body: unknown = null;
    try {
      body = await res.json();
    } catch {
      // ignore
    }
    throw new GramAdminError(
      res.status,
      body,
      `gram admin ${res.status} ${res.statusText}`,
    );
  }

  return res;
}

export async function gramAdminFetch<T>(
  path: string,
  init?: RequestInit,
): Promise<T> {
  const res = await gramAdminRequest(path, init, true);
  return (await res.json()) as T;
}

// Downloads use the same first-party admin session and error handling as reads.
export async function gramAdminDownload(path: string): Promise<Blob> {
  const res = await gramAdminRequest(
    path,
    { headers: { Accept: "application/octet-stream" } },
    true,
  );
  return res.blob();
}

// A mutation reports its own failure rather than taking the 401 redirect,
// which would sign the operator back in behind the action they just took.
export async function gramAdminMutation<T>(
  path: string,
  init?: RequestInit,
): Promise<T> {
  const res = await gramAdminRequest(path, init, false);
  return (await res.json()) as T;
}

// For an endpoint that answers 204. A mutation reports its own failure rather
// than taking the 401 redirect, which would sign the operator back in behind
// the action they just took.
async function gramAdminSend(path: string, init?: RequestInit): Promise<void> {
  await gramAdminRequest(path, init, false);
}

// Identity of the admin operator that owns the current session. The backend
// reads it from the OIDC session record, so it names the identity-provider
// account that signed in to this app, not any Speakeasy customer account.
export type AdminSessionInfo = {
  email: string;
  name?: string;
};

export function getSession(): Promise<AdminSessionInfo> {
  return gramAdminFetch<AdminSessionInfo>("/admin/session.get");
}

// `target` opens a project of the organization on its Overview, with a
// suspected connection problem open when it names one, instead of the home.
// The server checks both and builds the destination itself.
export function organizationDashboardUrl(
  organizationId: string,
  target?: { projectId: string; connectionProblemKey?: string },
): string {
  const query = new URLSearchParams({ organization_id: organizationId });
  if (target) {
    query.set("project_id", target.projectId);
    if (target.connectionProblemKey) {
      query.set("connection_problem_key", target.connectionProblemKey);
    }
  }
  return `/admin/organization.open-dashboard?${query.toString()}`;
}

// The same handoff `RecordHeader` renders, for a caller that has no form to
// render it in.
//
// A real <form> around a submit button is the better shape wherever there is a
// button, and RecordHeader keeps it. The command palette has no button: the row
// that triggers this unmounts with the dialog in the commit that follows a
// selection, so a form inside that row can be gone before it submits. This one
// lives on `document.body`, where closing the dialog cannot reach it.
//
// Every attribute is load-bearing, and each is the one RecordHeader gives its
// reason for:
//   - POST, so the admin origin check protects handoff issuance.
//   - `_blank`, so the admin record stays open in the tab the operator is in.
//   - `noopener` and deliberately not `noreferrer`: noreferrer makes Chromium
//     send `Origin: null` for this POST, which the admin CSRF middleware
//     correctly rejects.
//
// One element, reused, and never detached. Creating one per handoff and
// removing it after `submit()` is the obvious shape and it is a bug: submission
// is processed in a later task, and Firefox abandons the navigation when the
// form has left the document before that task runs. Keeping one settles the
// timing question without a timer to reason about, and leaves nothing
// accumulating behind it.
let handoffForm: HTMLFormElement | undefined;

function dashboardHandoffForm(): HTMLFormElement {
  handoffForm ??= (() => {
    const form = document.createElement("form");
    form.method = "post";
    form.target = "_blank";
    form.setAttribute("rel", "noopener");
    // It carries no controls and so draws nothing, but a form is still a block
    // box. Said outright rather than left to the user agent's margins.
    form.hidden = true;
    return form;
  })();

  // Re-attached rather than assumed attached: a submit from a form outside the
  // document does nothing at all, and a test harness that resets the document
  // between cases takes it back out.
  if (!handoffForm.isConnected) document.body.append(handoffForm);

  return handoffForm;
}

export function openOrganizationDashboard(organizationId: string): void {
  const form = dashboardHandoffForm();
  form.action = organizationDashboardUrl(organizationId);
  form.submit();
}

// Ends the admin session, then sends the browser into the OIDC flow.
//
// The endpoint deletes only the server-side record and leaves the `gram_admin`
// cookie in the browser. Asking for select_account after deleting the session
// makes logout visible and lets the operator choose a different account.
export async function logout(): Promise<void> {
  await gramAdminSend("/admin/auth.logout", { method: "POST" });
  window.location.href = "/admin/auth.login?prompt=select_account";
}

// Derived server-side from the `trials` table, so it is the only trustworthy
// account of whether an organization ever trialled.
//
// A runtime list with the union derived from it, rather than a bare union: a
// test can then walk every state the server can send, so a seventh state added
// here fails a test as well as the build. A type annotation alone is one
// careless edit from being deleted, and nothing would notice.
export const TRIAL_STATES = [
  "none",
  "running",
  "ending_soon",
  "expired",
  "demoted",
  "converted",
] as const;

// Not `string`: a typo in a state name has to be a build failure, because
// every surface that reads it maps the state to a colour.
export type TrialState = (typeof TRIAL_STATES)[number];

// Why a card could not start a self-serve trial: it is prepaid, or it already
// started another organization's trial.
export type TrialCardRejectionReason = "prepaid_card" | "card_used";

// Another organization that offered the same card. The server never sends the
// card fingerprint or any Stripe identifier.
export type AdminTrialCardSharingOrganization = {
  id: string;
  name: string;
  slug: string;
  // When that organization last offered a card.
  card_added_at: string;
  // Absent when the card started that organization's trial.
  rejection_reason?: TrialCardRejectionReason;
};

// Convenience method for the listOrganizations endpoint. Mirrors the backend
// payload shape from server/gen/admin/service.go.
export type AdminOrganization = {
  id: string;
  name: string;
  slug: string;
  account_type: string;
  workos_id?: string;
  // Absent unless the organization is linked to WorkOS and the deployment knows
  // its WorkOS environment.
  workos_dashboard_url?: string;
  stripe_customer_id?: string;
  stripe_subscription_id?: string;
  // Absent unless the matching Stripe ID is set and the deployment has a
  // Stripe API key that says which dashboard mode the IDs belong to.
  stripe_customer_dashboard_url?: string;
  stripe_subscription_dashboard_url?: string;
  whitelisted: boolean;
  // Staff-set label for organizations owned by Speakeasy employees for testing
  // and dogfooding. It grants nothing; analytics use it to leave them out.
  // Optional because the list and record reads return the server's JSON
  // unvalidated, and a server that predates the label leaves it out. Absent
  // reads as not internal.
  internal?: boolean;
  non_marketing_email_suppressed_at?: string;
  non_marketing_email_automatically_suppressed?: boolean;
  disabled_at?: string;
  trial_state?: TrialState;
  trial_ends_at?: string;
  trial_tier?: string;
  trial_converted_at?: string;
  trial_demoted_at?: string;
  // When the organization last offered a card to start its self-serve trial.
  // Absent when it never offered one, and absent on list rows: only the record
  // read selects it.
  trial_card_added_at?: string;
  // Why that card could not start the trial. Absent when it started the trial,
  // and absent on list rows.
  trial_card_rejection_reason?: TrialCardRejectionReason;
  // Other organizations that offered the same card, oldest first, each with
  // whether it started their trial. Absent when none did, and absent on list
  // rows.
  organizations_sharing_trial_card?: AdminTrialCardSharingOrganization[];
  // The flow that created the organization. Absent when nothing recorded one,
  // and absent on every row the list endpoint returns: only the record read
  // selects it.
  creation_source?: string;
  // Staff-entered link to the organization's adoption dashboard. Absent when
  // none is set, and absent on list rows: only the record read selects it.
  adoption_dashboard_url?: string;
  member_count: number;
  created_at: string;
  updated_at: string;
};

export type AdminStripeCustomer = {
  id: string;
  name?: string;
  email?: string;
  description?: string;
  livemode: boolean;
};

export function getStripeCustomer(
  organizationID: string,
  stripeCustomerID: string,
): Promise<AdminStripeCustomer> {
  const query = toSearchParams({
    organization_id: organizationID,
    stripe_customer_id: stripeCustomerID,
  });
  return gramAdminFetch<AdminStripeCustomer>(
    `/admin/organization.stripeCustomer?${query}`,
    { cache: "no-store" },
  );
}

export type SetAdoptionDashboardUrlRequest = {
  organization_id: string;
  // An https URL, or empty to clear the link.
  adoption_dashboard_url: string;
};

export function setAdoptionDashboardUrl(
  body: SetAdoptionDashboardUrlRequest,
): Promise<AdminOrganization> {
  return gramAdminMutation<AdminOrganization>(
    "/admin/organization.setAdoptionDashboardUrl",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

export type SetStripeCustomerRequest = {
  organization_id: string;
  stripe_customer_id: string;
};

export function setStripeCustomer(
  body: SetStripeCustomerRequest,
): Promise<AdminOrganization> {
  return gramAdminMutation<AdminOrganization>(
    "/admin/organization.setStripeCustomer",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

export type ListOrganizationsResult = {
  total: number;
  organizations: AdminOrganization[];
  next_cursor?: string;
};

// Set filters match any supplied value; omitted filters are unrestricted.
// Status is strict even for exact ID searches.
export type ListOrganizationsParams = {
  sort?: string;
  direction?: "asc" | "desc";
  page?: number;
  q?: string;
  account_types?: string[];
  trial_states?: string[];
  disabled_status?: "all" | "active" | "disabled";
  /** Text rather than boolean: omitUnset drops false, which is a real filter. */
  whitelisted?: "true" | "false";
  internal_status?: "all" | "internal" | "external";
  /** Nonnegative int64. Use decimal strings above Number.MAX_SAFE_INTEGER. */
  min_members?: number | string;
  /** Nonnegative int64. Unsafe numeric values are rejected before sending. */
  max_members?: number | string;
  /** Inclusive UTC calendar date, strictly YYYY-MM-DD (not a timestamp). */
  created_from?: string;
  /** Inclusive UTC calendar date, strictly YYYY-MM-DD (not a timestamp). */
  created_to?: string;
  cursor?: string;
  limit?: number;
};

export function listOrganizations(
  params: ListOrganizationsParams = {},
): Promise<ListOrganizationsResult> {
  for (const key of ["min_members", "max_members"] as const) {
    const value = params[key];
    if (value === undefined) continue;
    // Never convert a decimal string through Number: int64 exceeds JS precision.
    if (
      (typeof value === "number" && !Number.isSafeInteger(value)) ||
      !/^[0-9]+$/.test(String(value)) ||
      BigInt(value) > 9223372036854775807n
    ) {
      throw new RangeError(
        `${key} must be a nonnegative int64; use a decimal string for large values`,
      );
    }
  }
  for (const key of ["created_from", "created_to"] as const) {
    const value = params[key];
    if (value === undefined) continue;
    const date = new Date(`${value}T00:00:00.000Z`);
    if (
      !/^[0-9]{4}-[0-9]{2}-[0-9]{2}$/.test(value) ||
      !Number.isFinite(date.getTime()) ||
      date.toISOString().slice(0, 10) !== value
    ) {
      throw new RangeError(`${key} must be a valid YYYY-MM-DD UTC date`);
    }
  }
  const qs = toSearchParams(params).toString();
  return gramAdminFetch<ListOrganizationsResult>(
    `/admin/organizations.list${qs ? `?${qs}` : ""}`,
  );
}

export type AdminOrganizationStats = {
  total: number;
  created_last_7_days: number;
  /** Organizations on a paid account type, payg or enterprise. */
  customers: number;
  customers_created_last_7_days: number;
  trials_ending_soon: number;
  disabled: number;
  disabled_last_7_days: number;
};

export function getOrganizationStats(): Promise<AdminOrganizationStats> {
  return gramAdminFetch<AdminOrganizationStats>("/admin/organizations.stats");
}

export type AdminProjectDetail = {
  id: string;
  name: string;
  slug: string;
  organization_id: string;
  logo_asset_id?: string;
  functions_runner_version?: string;
  toolset_count: number;
  deployment_count: number;
  http_tool_count: number;
  environment_count: number;
  api_key_count: number;
  assistant_count: number;
  created_at: string;
  updated_at: string;
};

export function getProject(
  idOrSlug: string,
  organizationIdOrSlug?: string,
): Promise<AdminProjectDetail> {
  const qs = toSearchParams({
    id_or_slug: idOrSlug,
    organization_id_or_slug: organizationIdOrSlug,
  });
  return gramAdminFetch<AdminProjectDetail>(`/admin/project.get?${qs}`);
}

export function getOrganization(idOrSlug: string): Promise<AdminOrganization> {
  const qs = toSearchParams({ id_or_slug: idOrSlug });
  return gramAdminFetch<AdminOrganization>(`/admin/organization.get?${qs}`);
}

export function setOrganizationEmailSuppression(body: {
  id: string;
  suppressed: boolean;
}): Promise<AdminOrganization> {
  return gramAdminFetch<AdminOrganization>(
    "/admin/organization.emailSuppression.set",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

export type UpdateOrganizationRequest = {
  id: string;
  account_type?: string;
  whitelisted?: boolean;
  // Sent on its own: the endpoint rejects it alongside either field above.
  internal?: boolean;
};

export function updateOrganization(
  body: UpdateOrganizationRequest,
): Promise<AdminOrganization> {
  return gramAdminFetch<AdminOrganization>("/admin/organization.update", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

export type BulkUpdateAccountTypeRequest = {
  ids: string[];
  account_type: string;
};

// `updated_ids` is a set: the server states no order, so nothing may index into
// it or line it up against the request. `missing_ids` was not written, and a
// caller that drops it reports the write as having done more than it did.
export type BulkUpdateAccountTypeResult = {
  updated_ids: string[];
  missing_ids: string[];
};

// One statement for every id: an id that matches nothing comes back in
// missing_ids rather than failing the batch.
export function bulkUpdateAccountType(
  body: BulkUpdateAccountTypeRequest,
): Promise<BulkUpdateAccountTypeResult> {
  return gramAdminFetch<BulkUpdateAccountTypeResult>(
    "/admin/organizations.bulkUpdateAccountType",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

export type OrganizationRequest = {
  id: string;
};

export type MarkEnterpriseTrialConvertedResult = {
  organization_id: string;
  converted_at: string;
};

export function markEnterpriseTrialConverted(
  body: OrganizationRequest,
): Promise<MarkEnterpriseTrialConvertedResult> {
  return gramAdminMutation<MarkEnterpriseTrialConvertedResult>(
    "/admin/trial.convert",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

// The server's own bounds, mirrored so a value it would reject never leaves the
// browser. See MinTrialExtensionDays and MaxTrialExtensionDays in
// server/internal/constants/trials.go: zero moves nothing but updated_at, a
// negative shortens a trial through an endpoint named extend, and a year is
// where a trial becomes a contract.
export const MIN_TRIAL_EXTENSION_DAYS = 1;
export const MAX_TRIAL_EXTENSION_DAYS = 365;

// The server's own bounds for a re-arm, mirrored the way the extension bounds
// above are. See MinTrialRearmDays and MaxTrialRearmDays in
// server/internal/constants/trials.go: separate names from the extension pair
// they alias today, so reading the extension bound here would follow the wrong
// one on the day they diverge.
export const MIN_TRIAL_REARM_DAYS = 1;
export const MAX_TRIAL_REARM_DAYS = 365;

// The server's own bounds for a start, mirrored the way the re-arm bounds
// above are. See MinTrialStartDays and MaxTrialStartDays in
// server/internal/constants/trials.go.
export const MIN_TRIAL_START_DAYS = 1;
export const MAX_TRIAL_START_DAYS = 365;

export type CreateOrganizationRequest = {
  url: string;
  name: string;
  slug: string;
  ownership_confirmed: boolean;
};

export function createOrganization(
  body: CreateOrganizationRequest,
): Promise<AdminOrganization> {
  return gramAdminFetch<AdminOrganization>("/admin/organization.create", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

export type AdminProject = {
  id: string;
  name: string;
  slug: string;
  // Both server models: every mcp_servers row, plus every mcp_enabled toolset
  // no such row points at. Required on the wire, so 0 is an answer rather than
  // an omission. AGE-3276.
  mcp_server_count: number;
  created_at: string;
  updated_at: string;
};

export type ListOrganizationProjectsResult = {
  projects: AdminProject[];
};

export function listOrganizationProjects(
  organizationID: string,
): Promise<ListOrganizationProjectsResult> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<ListOrganizationProjectsResult>(
    `/admin/organization.projects?${qs}`,
  );
}

export type AdminProjectRedeployPreview = {
  organization_id: string;
  project_id: string;
  project_name: string;
  // Sent back as `expected_active_deployment_id`, so a redeploy clones the
  // deployment the operator reviewed or refuses.
  active_deployment_id: string;
  openapi_assets: number;
  function_assets: number;
  packages: number;
};

export function getProjectRedeployPreview(
  organizationID: string,
  projectID: string,
): Promise<AdminProjectRedeployPreview> {
  const qs = toSearchParams({
    organization_id: organizationID,
    project_id: projectID,
  });
  return gramAdminFetch<AdminProjectRedeployPreview>(
    `/admin/project.redeployPreview?${qs}`,
  );
}

export type RedeployProjectRequest = {
  organization_id: string;
  project_id: string;
  expected_active_deployment_id: string;
};

export type AdminProjectRedeployResult = {
  project_id: string;
  source_deployment_id: string;
  // Processing continues after this returns, and this deployment becomes active
  // only if it succeeds.
  deployment_id: string;
};

export function redeployProject(
  body: RedeployProjectRequest,
): Promise<AdminProjectRedeployResult> {
  return gramAdminMutation<AdminProjectRedeployResult>(
    "/admin/project.redeploy",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

export type AdminAssistantIdentityState =
  | "NEVER_CONFIGURED"
  | "ACTIVE"
  | "UNAVAILABLE";

export type AdminOrganizationAssistant = {
  id: string;
  name: string;
  project_id: string;
  project_slug: string;
  project_name: string;
  status: string;
  identity_state: AdminAssistantIdentityState;
  agent_id?: string;
  agent_name?: string;
  agent_name_repair_state?: "not_needed" | "pending" | "conflict";
  // 2 is the default runtime, 3 is Kit.
  runtime_version: number;
  created_by_user_id?: string;
  created_by_user_email?: string;
  // The migration makes the creator the new agent's owner, so an assistant
  // whose creator left the organization is skipped.
  creator_active: boolean;
  created_at: string;
};

export type AdminOrganizationAssistants = {
  organization_id: string;
  assistants: AdminOrganizationAssistant[];
};

export function listOrganizationAssistants(
  organizationID: string,
): Promise<AdminOrganizationAssistants> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<AdminOrganizationAssistants>(
    `/admin/organization.assistants?${qs}`,
  );
}

export type AdminAssistantMigrationOrganization = {
  id: string;
  name: string;
  slug: string;
  assistants: number;
};

export function listAssistantMigrationOrganizations(): Promise<{
  organizations: AdminAssistantMigrationOrganization[];
}> {
  return gramAdminFetch("/admin/assistants.organizations");
}

export type AdminAssistantNameRepairRun = {
  organization_id: string;
  repaired: number;
  conflicts: number;
  failed: number;
  results: {
    assistant_id: string;
    project_id: string;
    name: string;
    outcome: "repaired" | "conflict" | "failed";
  }[];
};

export function repairAssistantAgentNames(
  organizationID: string,
): Promise<AdminAssistantNameRepairRun> {
  return gramAdminMutation("/admin/organization.repairAssistantAgentNames", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ organization_id: organizationID }),
  });
}

export type AdminAssistantIdentityMigrationOutcome =
  | "migrated"
  | "already_migrated"
  | "needs_owner"
  | "failed";

export type AdminAssistantIdentityMigrationRun = {
  organization_id: string;
  migrated: number;
  already_migrated: number;
  needs_owner: number;
  failed: number;
  results: {
    assistant_id: string;
    project_id: string;
    name: string;
    outcome: AdminAssistantIdentityMigrationOutcome;
  }[];
};

export function migrateOrganizationAssistantIdentities(
  organizationID: string,
): Promise<AdminAssistantIdentityMigrationRun> {
  return gramAdminMutation<AdminAssistantIdentityMigrationRun>(
    "/admin/organization.migrateAssistantIdentities",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ organization_id: organizationID }),
    },
  );
}

export type AdminAssistantKitMigrationOutcome =
  | "switched"
  | "already_kit"
  | "needs_identity"
  | "ineligible"
  | "busy"
  | "failed";

export type AdminAssistantKitMigrationRun = {
  organization_id: string;
  switched: number;
  already_kit: number;
  needs_identity: number;
  ineligible: number;
  busy: number;
  failed: number;
  results: {
    assistant_id: string;
    project_id: string;
    name: string;
    outcome: AdminAssistantKitMigrationOutcome;
  }[];
};

// Moves the given assistants, or every live assistant of the organization when
// none are given, to the Kit runtime.
export function migrateOrganizationAssistantsToKit(
  organizationID: string,
  assistantIDs?: string[],
): Promise<AdminAssistantKitMigrationRun> {
  return gramAdminMutation<AdminAssistantKitMigrationRun>(
    "/admin/organization.migrateAssistantsToKit",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        organization_id: organizationID,
        assistant_ids: assistantIDs,
      }),
    },
  );
}

export type AdminMcpServerSource =
  | "toolset"
  | "remote"
  | "tunneled"
  | "unproxied"
  | "toolset_only";

export type AdminMcpServer = {
  // The mcp_servers row id, or the toolset id for a toolset-only server.
  id: string;
  name: string;
  // Omitted when the server has no routable address, such as an mcp_servers
  // row with no endpoint.
  url?: string;
  visibility: "disabled" | "private" | "public";
  // Remote MCP server upstream address; omitted for other server types.
  upstream_url?: string;
  source: AdminMcpServerSource;
  created_at: string;
};

export type ListProjectMcpServersResult = {
  mcp_servers: AdminMcpServer[];
};

export function listProjectMcpServers(
  organizationID: string,
  projectID: string,
): Promise<ListProjectMcpServersResult> {
  const qs = toSearchParams({
    organization_id: organizationID,
    project_id: projectID,
  });
  return gramAdminFetch<ListProjectMcpServersResult>(
    `/admin/project.mcpServers?${qs}`,
  );
}

export type AdminOrganizationMember = {
  id: string;
  email: string;
  display_name: string;
  last_login?: string;
  created_at: string;
  updated_at: string;
};

export type ListOrganizationMembersResult = {
  members: AdminOrganizationMember[];
  /** True when the organization has more members than the list holds. */
  truncated: boolean;
};

export function listOrganizationMembers(
  organizationID: string,
): Promise<ListOrganizationMembersResult> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<ListOrganizationMembersResult>(
    `/admin/organization.members?${qs}`,
  );
}

export type AdminChatAnalysisJudge = "work_units" | "business_memory";

export type AdminOrganizationChatAnalysisSettings = {
  organization_id: string;
  work_units_enabled: boolean;
  work_units_daily_cap: number;
  business_memory_enabled: boolean;
  business_memory_daily_cap: number;
  is_default: boolean;
};

export function getOrganizationChatAnalysisSettings(
  organizationID: string,
): Promise<AdminOrganizationChatAnalysisSettings> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<AdminOrganizationChatAnalysisSettings>(
    `/admin/organization.chatAnalysisSettings?${qs}`,
  );
}

export type AdminChatAnalysisTriggerResult = {
  projects_signaled: number;
};

export function triggerOrganizationChatAnalysis(
  organizationID: string,
): Promise<AdminChatAnalysisTriggerResult> {
  return gramAdminMutation<AdminChatAnalysisTriggerResult>(
    "/admin/organization.chatAnalysisTrigger",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ organization_id: organizationID }),
    },
  );
}

export function setOrganizationChatAnalysisSetting(input: {
  organizationID: string;
  judge: AdminChatAnalysisJudge;
  enabled: boolean;
  dailyCap: number;
}): Promise<AdminOrganizationChatAnalysisSettings> {
  return gramAdminMutation<AdminOrganizationChatAnalysisSettings>(
    "/admin/organization.chatAnalysisSettings",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        organization_id: input.organizationID,
        judge: input.judge,
        enabled: input.enabled,
        daily_cap: input.dailyCap,
      }),
    },
  );
}

export type AdminInferenceKeyType = RepairInferenceKeyRequestBody["keyType"];

export type AdminHooksRolloutPin = {
  version: number;
  set_by: string;
  set_at: string;
};

export type AdminHooksRolloutOverride = {
  organization_id: string;
  organization_name: string;
  organization_slug: string;
  pin: AdminHooksRolloutPin;
};

export type AdminHooksRolloutChange = {
  organization_id?: string;
  organization_slug?: string;
  version?: number;
  set_by: string;
  set_at: string;
};

export type AdminHooksRollout = {
  current_version: number;
  default_pin?: AdminHooksRolloutPin;
  canary_organization_slugs: string[];
  overrides: AdminHooksRolloutOverride[];
  recent_changes: AdminHooksRolloutChange[];
};

export type AdminHooksRolloutSource =
  | "canary"
  | "organization"
  | "default"
  | "legacy_flag";

export type AdminOrganizationHooksRollout = {
  organization_id: string;
  current_version: number;
  override?: AdminHooksRolloutPin;
  default_pin?: AdminHooksRolloutPin;
  source: AdminHooksRolloutSource;
  effective_version?: number;
  eligible?: boolean;
};

export type AdminHooksReleaseRepoVersion = {
  version: string;
  repos: number;
};

export type AdminHooksReleaseInstallVersion = {
  version: string;
  status: "current" | "behind" | "unsupported" | "unknown";
  installs: number;
};

export type AdminHooksReleaseFleet = {
  window_days: number;
  installs: number;
  installs_on_current: number;
  versions: AdminHooksReleaseInstallVersion[];
};

export type AdminHooksReleaseProgress = {
  current_version: number;
  current_binary_version?: string;
  organizations: number;
  organizations_cleared: number;
  organizations_held: number;
  organizations_on_legacy_flag: number;
  repos: number;
  repos_on_current: number;
  repo_versions: AdminHooksReleaseRepoVersion[];
  fleet?: AdminHooksReleaseFleet;
};

export function getHooksReleaseProgress(): Promise<AdminHooksReleaseProgress> {
  return gramAdminFetch<AdminHooksReleaseProgress>(
    "/admin/hooksRollout.progress",
  );
}

export function getHooksRollout(): Promise<AdminHooksRollout> {
  return gramAdminFetch<AdminHooksRollout>("/admin/hooksRollout.get");
}

export function setHooksRolloutDefault(
  version: number,
): Promise<AdminHooksRollout> {
  return gramAdminMutation<AdminHooksRollout>(
    "/admin/hooksRollout.setDefault",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ version }),
    },
  );
}

export function getOrganizationHooksRollout(
  organizationID: string,
): Promise<AdminOrganizationHooksRollout> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<AdminOrganizationHooksRollout>(
    `/admin/organization.hooksRollout?${qs}`,
  );
}

export function setOrganizationHooksRollout(input: {
  organizationID: string;
  version: number;
}): Promise<AdminOrganizationHooksRollout> {
  return gramAdminMutation<AdminOrganizationHooksRollout>(
    "/admin/organization.setHooksRollout",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        organization_id: input.organizationID,
        version: input.version,
      }),
    },
  );
}

export function clearOrganizationHooksRollout(
  organizationID: string,
): Promise<AdminOrganizationHooksRollout> {
  return gramAdminMutation<AdminOrganizationHooksRollout>(
    "/admin/organization.clearHooksRollout",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ organization_id: organizationID }),
    },
  );
}

export type AdminInferenceKeyLimit = {
  key_type: string;
  monthly_credits: number;
};

export function setInferenceKeyMonthlyLimit(input: {
  organizationID: string;
  keyType: AdminInferenceKeyType;
  monthlyCredits: number;
}): Promise<AdminInferenceKeyLimit> {
  return gramAdminMutation<AdminInferenceKeyLimit>(
    "/admin/organization.setInferenceKeyMonthlyLimit",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        organization_id: input.organizationID,
        key_type: input.keyType,
        monthly_credits: input.monthlyCredits,
      }),
    },
  );
}

export type AdminInferenceSpendMonth = {
  period_start: string;
  period_end: string;
  spend_usd: string;
};

export function getInferenceSpendHistory(
  organizationID: string,
): Promise<AdminInferenceSpendMonth[]> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<AdminInferenceSpendMonth[]>(
    `/admin/organization.inferenceSpendHistory?${qs}`,
  );
}

export type AdminPaygBillingSummary = {
  period_start: string;
  period_end: string;
  tum_tokens: number;
  tum_unit_price_usd: string;
  tum_cost_usd: string;
  other_inference_spend_usd: string;
  recorded_through?: string;
  estimated_total_usd: string;
};

export type AdminStripeSubscriptionStatus =
  | "incomplete"
  | "incomplete_expired"
  | "trialing"
  | "active"
  | "past_due"
  | "canceled"
  | "unpaid"
  | "paused";

export type AdminStripeSubscription = {
  status: AdminStripeSubscriptionStatus;
  current_period_start: string;
  current_period_end: string;
  trial_start?: string;
  trial_end?: string;
  cancel_at_period_end: boolean;
  cancel_at?: string;
  canceled_at?: string;
  payment_failed: boolean;
};

export function getPaygBillingSummary(
  organizationID: string,
): Promise<AdminPaygBillingSummary> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<AdminPaygBillingSummary>(
    `/admin/organization.paygBillingSummary?${qs}`,
  );
}

export function getStripeSubscription(
  organizationID: string,
): Promise<AdminStripeSubscription> {
  const qs = toSearchParams({ organization_id: organizationID });
  return gramAdminFetch<AdminStripeSubscription>(
    `/admin/organization.stripeSubscription?${qs}`,
  );
}

function updateStripeSubscription(
  path: string,
  organizationID: string,
): Promise<AdminStripeSubscription> {
  return gramAdminMutation<AdminStripeSubscription>(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ organization_id: organizationID }),
  });
}

export function cancelStripeSubscription(
  organizationID: string,
): Promise<AdminStripeSubscription> {
  return updateStripeSubscription(
    "/admin/organization.cancelStripeSubscription",
    organizationID,
  );
}

export function resumeStripeSubscription(
  organizationID: string,
): Promise<AdminStripeSubscription> {
  return updateStripeSubscription(
    "/admin/organization.resumeStripeSubscription",
    organizationID,
  );
}

export type AdminUserOrganization = {
  id: string;
  name: string;
  slug: string;
  disabled_at?: string;
};
export type AdminUser = {
  id: string;
  display_name: string;
  email: string;
  last_login?: string;
  organizations: AdminUserOrganization[];
  organization_count: number;
};
export type AdminListUsersResult = {
  users: AdminUser[];
  total: number;
  page: number;
  limit: number;
};
export type AdminListUserOrganizationsResult = {
  organizations: AdminUserOrganization[];
  total: number;
  page: number;
  limit: number;
};
export function listUsers(
  params: { q?: string; page?: number; limit?: number },
  signal?: AbortSignal,
): Promise<AdminListUsersResult> {
  return gramAdminFetch(`/admin/users.list?${toSearchParams(params)}`, {
    signal,
  });
}
export function listUserOrganizations(
  params: { user_id: string; page?: number; limit?: number },
  signal?: AbortSignal,
): Promise<AdminListUserOrganizationsResult> {
  return gramAdminFetch(
    `/admin/users.organizations.list?${toSearchParams(params)}`,
    { signal },
  );
}

// Staff API key revocation. Both calls are POSTs so a full key value never
// lands in a URL or an access log.
export type ApiKeyRevocationScope = "key" | "project" | "organization";

export type AdminRevocableAPIKey = {
  id: string;
  organization_id: string;
  /** True when the owning organization is the Speakeasy staff organization. */
  organization_internal: boolean;
  project_id?: string;
  project_name?: string;
  project_slug?: string;
  name: string;
  key_prefix: string;
  scopes: string[];
  kind: "legacy" | "agent";
  /** The live LiteLLM instance this key belongs to. Revoking the key retires it. */
  litellm_instance_name?: string;
  created_by_email?: string;
  created_at: string;
  last_accessed_at?: string;
  expires_at?: string;
};

export type AdminAPIKeyRevocationPreview = { keys: AdminRevocableAPIKey[] };

export type AdminAPIKeyRevocationResult = {
  revoked_count: number;
  revoked_keys: AdminRevocableAPIKey[];
};

export function previewAPIKeyRevocation(
  scope: ApiKeyRevocationScope,
  values: string[],
): Promise<AdminAPIKeyRevocationPreview> {
  return gramAdminMutation<AdminAPIKeyRevocationPreview>(
    "/admin/apiKeys.revocationPreview",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ scope, values }),
    },
  );
}

export function revokeAPIKeys(
  scope: ApiKeyRevocationScope,
  values: string[],
  keyIds: string[],
): Promise<AdminAPIKeyRevocationResult> {
  return gramAdminMutation<AdminAPIKeyRevocationResult>(
    "/admin/apiKeys.revoke",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ scope, values, key_ids: keyIds }),
    },
  );
}

/** A project or organization a staff revocation can name. */
export type AdminAPIKeyRevocationTarget = {
  /** Project ID or organization ID, matching the search scope. */
  id: string;
  name: string;
  slug: string;
  /** The project's organization, or the organization itself. */
  organization_id: string;
  organization_name: string;
  organization_slug: string;
  /** True when that organization is the Speakeasy staff organization. */
  internal: boolean;
  /** Live keys a revocation of this target would match. */
  live_key_count: number;
};

export function searchAPIKeyRevocationTargets(
  scope: Exclude<ApiKeyRevocationScope, "key">,
  q: string,
  signal?: AbortSignal,
  limit = 20,
): Promise<{ targets: AdminAPIKeyRevocationTarget[] }> {
  const qs = toSearchParams({ scope, q: q.trim() || undefined, limit });
  return gramAdminFetch<{ targets: AdminAPIKeyRevocationTarget[] }>(
    `/admin/apiKeys.revocationTargets?${qs}`,
    { signal },
  );
}

// The chat transcript backfill endpoints are not in the generated admin SDK, so
// their types are written here.

/** One organization of a chat transcript backfill. */
export type ChatTranscriptBackfillOrganization = {
  organization_id: string;
  /** skipped: none of its projects is in shadow mode. */
  organization_status: "waiting" | "sealing" | "failed" | "done" | "skipped";
  total_messages: number;
  processed_messages: number;
  unsealable_messages: number;
  skipped_projects: number;
};

/** The latest chat transcript backfill, over all its organizations. */
export type ChatTranscriptBackfill = {
  backfill_status:
    | "running"
    | "pausing"
    | "paused"
    | "stopping"
    | "completed"
    | "stopped"
    | "unreachable";
  chunk_size: number;
  /** Chunks sealed at once, however many organizations the run covers. */
  concurrency: number;
  /** Grows while unplanned_organizations is not zero. */
  total_messages: number;
  processed_messages: number;
  sealed_messages: number;
  unsealable_messages: number;
  chunks_completed: number;
  chunks_left: number;
  /** Organizations the run has not counted yet. */
  unplanned_organizations: number;
  organizations: ChatTranscriptBackfillOrganization[];
  messages_per_second?: number;
  eta_seconds?: number;
  last_error?: string;
  requested_by: string;
  started_at: string;
  paused_at?: string;
  paused_by?: string;
  finished_at?: string;
};

export type ChatTranscriptOrganization = {
  id: string;
  name: string;
  slug: string;
};

/** How many of an organization's chat messages have a current transcript. */
export type ChatTranscriptCompletion = {
  organization_id: string;
  total_messages: number;
  sealed_messages: number;
};

export type ChatTranscriptCompletionPage = {
  organizations: ChatTranscriptCompletion[];
  next_cursor?: string;
};

/** The latest run, and the speed limit every run keeps to. */
export type ChatTranscriptBackfillState = {
  /** null when there is no run. */
  run: ChatTranscriptBackfill | null;
  /** The most messages a run seals a second, all chunks together.
   * Undefined when the server could not read it. */
  max_messages_per_second?: number;
};

export async function getChatTranscriptBackfill(): Promise<ChatTranscriptBackfillState> {
  const result = await gramAdminFetch<{
    run?: ChatTranscriptBackfill;
    max_messages_per_second?: number;
  }>("/admin/chatTranscriptBackfill.get");
  return {
    run: result.run ?? null,
    max_messages_per_second: result.max_messages_per_second,
  };
}

/** Bounds of the speed limit, as the server enforces them. */
export const chatTranscriptBackfillSpeedBounds = { min: 50, max: 3000 };

export async function setChatTranscriptBackfillSpeed(
  maxMessagesPerSecond: number,
): Promise<number> {
  const result = await gramAdminMutation<{ max_messages_per_second: number }>(
    "/admin/chatTranscriptBackfill.speed",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ max_messages_per_second: maxMessagesPerSecond }),
    },
  );
  return result.max_messages_per_second;
}

export async function listChatTranscriptOrganizations(): Promise<
  ChatTranscriptOrganization[]
> {
  const result = await gramAdminFetch<{
    organizations: ChatTranscriptOrganization[];
  }>("/admin/chatTranscriptBackfill.organizations");
  return result.organizations;
}

export function listChatTranscriptCompletion(
  cursor: string | undefined,
  signal?: AbortSignal,
): Promise<ChatTranscriptCompletionPage> {
  const qs = toSearchParams({ cursor }).toString();
  return gramAdminFetch<ChatTranscriptCompletionPage>(
    `/admin/chatTranscriptBackfill.completion${qs ? `?${qs}` : ""}`,
    { signal },
  );
}

export function startChatTranscriptBackfill(
  organizationIds: string[],
): Promise<ChatTranscriptBackfill> {
  return gramAdminMutation<ChatTranscriptBackfill>(
    "/admin/chatTranscriptBackfill.start",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ organization_ids: organizationIds }),
    },
  );
}

/** shadow seals a transcript beside the plaintext of every new message;
 * encrypted keeps new messages only in their transcript. */
export type ChatTranscriptMode = "plaintext" | "shadow" | "encrypted";

export type ChatTranscriptProject = {
  id: string;
  name: string;
  slug: string;
  transcript_mode: ChatTranscriptMode;
  mode_changed_at?: string;
  total_messages: number;
  sealed_messages: number;
};

export type ChatTranscriptModeChange = {
  project_id: string;
  changed: boolean;
  /** Why the project is not ready for the mode. */
  reason?: string;
};

export async function listChatTranscriptProjects(
  organizationId: string,
): Promise<ChatTranscriptProject[]> {
  const qs = toSearchParams({ organization_id: organizationId }).toString();
  const result = await gramAdminFetch<{ projects: ChatTranscriptProject[] }>(
    `/admin/chatTranscriptMode.projects?${qs}`,
  );
  return result.projects;
}

export async function setChatTranscriptMode(change: {
  organizationId: string;
  projectIds: string[];
  mode: "shadow";
}): Promise<ChatTranscriptModeChange[]> {
  const result = await gramAdminMutation<{
    changes: ChatTranscriptModeChange[];
  }>("/admin/chatTranscriptMode.set", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      organization_id: change.organizationId,
      project_ids: change.projectIds,
      transcript_mode: change.mode,
    }),
  });
  return result.changes;
}

export type ChatTranscriptBackfillAction = "pause" | "resume" | "stop";

export function controlChatTranscriptBackfill(
  action: ChatTranscriptBackfillAction,
): Promise<ChatTranscriptBackfill> {
  return gramAdminMutation<ChatTranscriptBackfill>(
    "/admin/chatTranscriptBackfill.control",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action }),
    },
  );
}
