import * as authz from "@/lib/authz.gen";
import { getRuntimeConfig, type RuntimeConfig } from "@/lib/runtime-config";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import { firstPartyHosts } from "@/lib/utils";

// The shared read-only demo org. Sessions enter it via /explore-demo
// (auth.enterDemo) or the platform-admin override cookie; identity is carried
// by the org slug on the frontend.
export const DEMO_ORG_SLUG = "acme-demo";

// The demo org is seeded with a single project. New visitors land here so
// they see sample data instead of the empty org home.
const DEMO_PROJECT_SLUG = "default";
// The demo org lives in the US production deployment. Every other deployment
// (local, dev, previews, other partitions) links there.
const DEMO_APP_ORIGIN = "https://app.getgram.ai";
const DEMO_APP_HOST = new URL(DEMO_APP_ORIGIN).hostname;

export const DEMO_LANDING_PATH = `/${DEMO_ORG_SLUG}/projects/${DEMO_PROJECT_SLUG}`;

/**
 * Query-parameter key used by ExploreDemo to land the visitor on a specific
 * page after switching their session into the demo org.
 */
export const DEMO_REDIRECT_PARAM = "redirect";

/**
 * Link to the demo-org equivalent of a page. Routes through /explore-demo so
 * auth.enterDemo runs first — a direct deep link would fail for users whose
 * session is scoped to a different org.
 */
export function demoProjectPageHref(
  pathname: string,
  projectSlug?: string,
  currentOrigin = window.location.origin,
  config: RuntimeConfig = getRuntimeConfig(),
): string {
  const projectRoot = projectSlug ? `/projects/${projectSlug}` : undefined;
  const projectRootIndex = projectRoot ? pathname.indexOf(projectRoot) : -1;
  const pagePath =
    projectRootIndex >= 0
      ? pathname.slice(projectRootIndex + (projectRoot?.length ?? 0))
      : "";

  const demoPath = `${DEMO_LANDING_PATH}${pagePath}`;
  // The demo's own deployment serves /explore-demo on each of its hosts; stay
  // on the current one so the host-only session cookie is kept.
  const origin = firstPartyHosts(currentOrigin, config).includes(DEMO_APP_HOST)
    ? ""
    : DEMO_APP_ORIGIN;
  return `${origin}/explore-demo?${DEMO_REDIRECT_PARAM}=${encodeURIComponent(demoPath)}`;
}

// Set by the /explore-demo page before switching, so Exit demo can return a
// multi-org user to the org they actually came from.
export const PRE_DEMO_ORG_KEY = "gram:pre-demo-org";

// Shown wherever a change is refused in the demo org: toasts and the tooltip
// on a disabled control. The demo is read-only for everyone, so the usual
// "ask an admin for access" copy would send visitors after something no one
// can grant.
export const DEMO_READ_ONLY_TITLE = "This demo is read-only";
export const DEMO_READ_ONLY_MESSAGE =
  "Changes are turned off in the demo organization. Create your own organization to try this.";

/**
 * Whether a dashboard path is inside the demo org (`/:orgSlug/...`). It reads
 * the current page by default, and is false where there is no page.
 */
export function isDemoOrgPath(
  pathname: string = globalThis.location?.pathname ?? "",
): boolean {
  return pathname.split("/")[1] === DEMO_ORG_SLUG;
}

/**
 * What the Project Assistant surfaces say when no assistant can be set up for
 * the project: in the demo no one can, so it does not point at an admin.
 */
export function projectAssistantUnavailableMessage(): string {
  return isDemoOrgPath()
    ? "The Project Assistant is not available in the read-only demo."
    : "Ask an admin to enable the Project Assistant for this project.";
}

/**
 * The scope a page needs to show what an organization admin may view without
 * changing anything, such as costs and risk findings. The read-only demo asks
 * for org:demo_admin_read, which only the demo holds. Every other organization
 * asks for org:admin, as the server does, so a block on org:admin still hides
 * these pages.
 */
export function orgAdminReadScope(orgSlug: string): Scope {
  return orgSlug === DEMO_ORG_SLUG ? "org:demo_admin_read" : "org:admin";
}

/** orgAdminReadScope as a check on the organization. */
export function orgAdminReadCheck(organization: {
  id: string;
  slug: string;
}): authz.Check {
  return organization.slug === DEMO_ORG_SLUG
    ? authz.org(organization.id).demoAdminRead()
    : authz.org(organization.id).admin();
}
