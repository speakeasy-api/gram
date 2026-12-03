import {
  CodeChallengeMethod,
  KeyScope,
} from "@gram/client/models/components/authorizerequestbody.js";
import type { OrganizationEntry } from "@gram/client/models/components/organizationentry.js";
import type { ProjectEntry } from "@gram/client/models/components/projectentry.js";
import { useCliAuthAuthorizeMutation } from "@gram/client/react-query/cliAuthAuthorize";
import { useSwitchScopesMutation } from "@gram/client/react-query/switchScopes";
import { useEffect, useRef, useState } from "react";
import { CenteredPage } from "@/components/page-templates";
import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { useSessionData } from "@/contexts/Auth";
import { recordOrganizationSwitch } from "@/lib/organization-host";

interface CliCallbackProps {
  localCallbackUrl: string;
  keyScope?: string | null;
  projectSlug?: string | null;
  organizationId?: string | null;
  codeChallenge?: string | null;
  codeChallengeMethod?: string | null;
}

type ValidatedKeyScope = "agent_user" | "producer" | "hooks";

type ValidatedLink =
  | {
      ok: true;
      callbackUrl: string;
      destinationHost: string;
      codeChallenge: string;
      keyScope: ValidatedKeyScope;
    }
  | {
      ok: false;
      error: string;
    };

const PREFERRED_PROJECT_KEY = "preferredProject";
const S256_CHALLENGE_PATTERN = /^[A-Za-z0-9\-_]{43}$/;

const errEmbeddedFrame =
  "Sign-in confirmation cannot be opened inside another page. Start sign-in directly from your terminal.";
const errInvalidCallback =
  "Callback URL must use HTTP or HTTPS on localhost, 127.0.0.1, or ::1 without credentials or fragments.";
const errMissingPkce =
  "This sign-in link is missing required security parameters. Update your Speakeasy CLI to 0.19.4 or later and start sign-in again.";
const errMissingPkceHooks =
  "This hooks sign-in link is missing required security parameters. Update your Speakeasy hooks plugin to the latest version and start sign-in again.";
const errUnsupportedScope =
  "This sign-in link requested an unsupported access level. Update your Speakeasy client and start sign-in again.";
const errWrongOrganization =
  "This sign-in link belongs to an organization your account is not a member of. Sign in with an account in that organization and try again.";
const errSwitchFailed =
  "Could not switch to the requested organization. Switch to it in the dashboard and try again.";
const errProjectUnavailable =
  "The approved project is unavailable after switching organizations. Reload the page and confirm again.";

const scopeCopy: Record<
  ValidatedKeyScope,
  {
    eyebrow: string;
    title: string;
    label: string;
    description: string;
  }
> = {
  producer: {
    eyebrow: "CLI sign-in",
    title: "Approve CLI sign-in",
    label: "Organization-wide CLI access",
    description:
      "Manage resources across this organization from the Speakeasy CLI. Requires organization admin access.",
  },
  agent_user: {
    eyebrow: "Device sign-in",
    title: "Approve device sign-in",
    label: "Per-user device access",
    description:
      "Connect a local Speakeasy client using your personal account.",
  },
  hooks: {
    eyebrow: "Hooks sign-in",
    title: "Approve hooks sign-in",
    label: "Organization-wide hooks access",
    description:
      "Report coding-agent hook telemetry and evaluate policies across this organization for your account.",
  },
};

/**
 * CliCallback presents an explicit confirmation screen before completing
 * PKCE-based sign-in for local clients such as the Speakeasy CLI and device
 * agent. Nothing is switched, authorized, or redirected until the user clicks
 * Approve sign-in.
 */
export default function CliCallback(props: CliCallbackProps): JSX.Element {
  const {
    localCallbackUrl,
    keyScope,
    projectSlug,
    organizationId,
    codeChallenge,
    codeChallengeMethod,
  } = props;
  const { session, status } = useSessionData();
  const { mutateAsync: authorizeCode } = useCliAuthAuthorizeMutation();
  const { mutateAsync: switchScopes } = useSwitchScopesMutation();
  const [canceled, setCanceled] = useState(false);
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);
  const submittingRef = useRef(false);

  const framed = isEmbeddedInFrame();
  const validatedLink = validateSignInLink({
    localCallbackUrl,
    keyScope,
    codeChallenge,
    codeChallengeMethod,
  });

  useEffect(() => {
    if (framed || !validatedLink.ok) return;
    if (status === "pending") return;

    const redirectUrl = encodeURIComponent(window.location.href);
    if (!session?.session) {
      window.location.href = `/login?redirect=${redirectUrl}`;
      return;
    }

    if (!session?.activeOrganizationId) {
      window.location.href = `/sign-up?redirect=${redirectUrl}`;
      return;
    }
  }, [framed, validatedLink.ok, session, status]);

  if (framed) {
    return <FailedScreen error={errEmbeddedFrame} />;
  }

  if (!validatedLink.ok) {
    return <FailedScreen error={validatedLink.error} />;
  }

  if (
    status === "pending" ||
    !session?.session ||
    !session.activeOrganizationId
  ) {
    return <LoadingScreen />;
  }

  if (canceled) {
    return <CanceledScreen />;
  }

  const targetOrg = resolveTargetOrganization(session, organizationId);
  if (!targetOrg) {
    return <FailedScreen error={errWrongOrganization} />;
  }

  const needsOrgSwitch = targetOrg.id !== session.activeOrganizationId;
  const currentOrgName =
    session.organization.name ||
    session.organization.slug ||
    "your current organization";
  const targetOrgName =
    targetOrg.name || targetOrg.slug || "Current organization";
  const resolvedProject = selectCallbackProject(
    targetOrg.projects ?? [],
    projectSlug,
  );
  const copy = scopeCopy[validatedLink.keyScope];

  async function handleApprove(): Promise<void> {
    if (!session || !validatedLink.ok || !targetOrg) return;
    if (submittingRef.current) return;

    submittingRef.current = true;
    setIsSubmitting(true);
    setSubmitError(null);

    try {
      let activeSessionToken = session.session;
      let activeProjects = targetOrg.projects ?? [];

      if (needsOrgSwitch) {
        await switchScopes({
          request: {
            organizationId: targetOrg.id,
            gramSession: session.session,
          },
        });
        recordOrganizationSwitch(targetOrg.id);
        const refetched = await session.refetch();
        if (refetched.activeOrganizationId !== targetOrg.id) {
          throw new Error(errSwitchFailed);
        }
        activeSessionToken = refetched.session || session.session;
        activeProjects = refetched.organization?.projects ?? [];

        if (resolvedProject) {
          if (!activeProjects.some((p) => p.slug === resolvedProject.slug)) {
            throw new Error(errProjectUnavailable);
          }
        } else if (activeProjects.length > 0) {
          throw new Error(errProjectUnavailable);
        }
      }

      const requestedKeyScope =
        validatedLink.keyScope === "producer"
          ? KeyScope.Producer
          : validatedLink.keyScope === "hooks"
            ? KeyScope.Hooks
            : undefined;
      const result = await authorizeCode({
        request: {
          gramSession: activeSessionToken,
          authorizeRequestBody: {
            codeChallenge: validatedLink.codeChallenge,
            codeChallengeMethod: CodeChallengeMethod.S256,
            callbackUrl: validatedLink.callbackUrl,
            organizationId: targetOrg.id,
            keyScope: requestedKeyScope,
            projectSlug: resolvedProject?.slug ?? undefined,
          },
        },
      });

      const redirectTarget = parseLoopbackCallback(result.redirectUrl);
      if (!redirectTarget) {
        throw new Error("Server returned an invalid callback destination");
      }

      window.location.replace(redirectTarget.normalizedUrl);
    } catch (err) {
      submittingRef.current = false;
      setIsSubmitting(false);
      setSubmitError(
        err instanceof Error ? err.message : "Could not complete sign-in",
      );
    }
  }

  function handleCancel(): void {
    if (submittingRef.current) return;
    setCanceled(true);
  }

  return (
    <CenteredPage contentClassName="max-w-lg">
      <section className="bg-card w-full border text-left">
        <header className="border-b px-6 py-6">
          <p className="text-eyebrow">{copy.eyebrow}</p>
          <h1 className="text-display-xs mt-1 font-thin">{copy.title}</h1>
          {session.user.email ? (
            <p className="text-muted-foreground mt-1.5 text-sm">
              Signed in as{" "}
              <span className="text-foreground font-mono">
                {session.user.email}
              </span>
            </p>
          ) : null}
        </header>

        <p className="text-default-warning border-b px-6 py-3 text-xs">
          This sign-in sends a one-time code to a local address on your device.
          Only approve if you just started this sign-in on this computer.
        </p>

        <dl className="divide-y border-b px-6">
          <div className="py-4">
            <dt className="text-eyebrow">Organization</dt>
            <dd className="mt-1 text-sm font-medium break-words">
              {targetOrgName}
            </dd>
            {needsOrgSwitch ? (
              <dd className="text-default-warning mt-1 text-xs">
                Approving switches your active organization from{" "}
                {currentOrgName} to {targetOrgName}.
              </dd>
            ) : null}
          </div>

          <div className="py-4">
            <dt className="text-eyebrow">Access</dt>
            <dd className="mt-1 text-sm font-medium">{copy.label}</dd>
            <dd className="text-muted-foreground mt-0.5 text-xs">
              {copy.description}
            </dd>
          </div>

          {resolvedProject ? (
            <div className="py-4">
              <dt className="text-eyebrow">
                {validatedLink.keyScope === "agent_user"
                  ? "Project"
                  : "Default project"}
              </dt>
              <dd className="mt-1 text-sm break-words">
                {resolvedProject.name || resolvedProject.slug}
              </dd>
            </div>
          ) : null}

          <div className="py-4">
            <dt className="text-eyebrow">Local destination</dt>
            <dd className="mt-1 font-mono text-sm break-all">
              {validatedLink.destinationHost}
            </dd>
          </div>
        </dl>

        {submitError ? (
          <div className="border-b px-6 py-4">
            <Alert variant="error" title="Could not complete sign-in">
              {submitError}
            </Alert>
          </div>
        ) : null}

        <div className="flex items-center justify-end gap-3 px-6 py-4">
          <Button
            variant="secondary"
            disabled={isSubmitting}
            onClick={handleCancel}
          >
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={isSubmitting}
            onClick={() => {
              void handleApprove();
            }}
          >
            {isSubmitting ? "Approving…" : "Approve sign-in"}
          </Button>
        </div>
      </section>
    </CenteredPage>
  );
}

function LoadingScreen(): JSX.Element {
  return (
    <CenteredPage contentClassName="max-w-lg">
      <section className="bg-card w-full border p-6 text-left">
        <p className="text-eyebrow">Sign-in</p>
        <h1 className="text-display-xs mt-1 font-thin">Preparing sign-in…</h1>
        <p className="text-muted-foreground mt-2 text-sm">
          Checking your session before showing confirmation details.
        </p>
      </section>
    </CenteredPage>
  );
}

function FailedScreen({ error }: { error: string }): JSX.Element {
  return (
    <CenteredPage contentClassName="max-w-lg">
      <section className="bg-card w-full border p-6 text-left">
        <p className="text-eyebrow text-default-destructive">Sign-in blocked</p>
        <h1 className="text-display-xs mt-1 font-thin">Could not sign in</h1>
        <p className="text-muted-foreground mt-2 text-sm">{error}</p>
      </section>
    </CenteredPage>
  );
}

function CanceledScreen(): JSX.Element {
  return (
    <CenteredPage contentClassName="max-w-lg">
      <section className="bg-card w-full border p-6 text-left">
        <p className="text-eyebrow">Sign-in canceled</p>
        <h1 className="text-display-xs mt-1 font-thin">
          No access was granted
        </h1>
        <p className="text-muted-foreground mt-2 text-sm">
          You can close this tab and return to your terminal.
        </p>
      </section>
    </CenteredPage>
  );
}

function isEmbeddedInFrame(): boolean {
  try {
    return window.self !== window.top;
  } catch {
    return true;
  }
}

function parseLoopbackCallback(
  rawUrl: string | undefined,
): { normalizedUrl: string; destinationHost: string } | null {
  if (!rawUrl) return null;

  try {
    const parsed = new URL(rawUrl);
    const isHttp = parsed.protocol === "http:" || parsed.protocol === "https:";
    if (!isHttp) return null;
    if (
      parsed.username !== "" ||
      parsed.password !== "" ||
      parsed.hash !== ""
    ) {
      return null;
    }

    const hostname = parsed.hostname.toLowerCase();
    const isLoopback =
      hostname === "localhost" ||
      hostname === "127.0.0.1" ||
      hostname === "[::1]" ||
      hostname === "::1";
    if (!isLoopback) return null;

    if (parsed.port !== "") {
      const port = Number(parsed.port);
      if (!Number.isInteger(port) || port < 1 || port > 65535) {
        return null;
      }
    }

    const defaultPort = parsed.protocol === "https:" ? "443" : "80";
    const displayHost = hostname === "::1" ? "[::1]" : hostname;
    const destinationHost = `${displayHost}:${parsed.port || defaultPort}`;

    return {
      normalizedUrl: parsed.toString(),
      destinationHost,
    };
  } catch {
    return null;
  }
}

function validateSignInLink(params: {
  localCallbackUrl: string;
  keyScope?: string | null;
  codeChallenge?: string | null;
  codeChallengeMethod?: string | null;
}): ValidatedLink {
  const parsedCallback = parseLoopbackCallback(params.localCallbackUrl);
  if (!parsedCallback) {
    return { ok: false, error: errInvalidCallback };
  }

  if (
    !params.codeChallenge ||
    !S256_CHALLENGE_PATTERN.test(params.codeChallenge) ||
    params.codeChallengeMethod !== CodeChallengeMethod.S256
  ) {
    return {
      ok: false,
      error:
        params.keyScope === KeyScope.Hooks
          ? errMissingPkceHooks
          : errMissingPkce,
    };
  }

  let validatedScope: ValidatedKeyScope;
  switch (params.keyScope) {
    case undefined:
    case null:
    case "":
    case KeyScope.AgentUser:
      validatedScope = "agent_user";
      break;
    case KeyScope.Producer:
      validatedScope = "producer";
      break;
    case KeyScope.Hooks:
      validatedScope = "hooks";
      break;
    default:
      return { ok: false, error: errUnsupportedScope };
  }

  return {
    ok: true,
    callbackUrl: parsedCallback.normalizedUrl,
    destinationHost: parsedCallback.destinationHost,
    codeChallenge: params.codeChallenge,
    keyScope: validatedScope,
  };
}

function resolveTargetOrganization(
  session: NonNullable<ReturnType<typeof useSessionData>["session"]>,
  requestedOrganizationId: string | null | undefined,
): OrganizationEntry | null {
  if (!requestedOrganizationId) {
    return session.organization;
  }
  return (
    session.organizations.find((org) => org.id === requestedOrganizationId) ??
    null
  );
}

function selectCallbackProject(
  projects: ProjectEntry[],
  requestedProjectSlug: string | null | undefined,
): ProjectEntry | null {
  if (requestedProjectSlug) {
    const matched = projects.find((p) => p.slug === requestedProjectSlug);
    if (matched) return matched;
  }

  let preferredProject: string | null = null;
  try {
    preferredProject = localStorage.getItem(PREFERRED_PROJECT_KEY);
  } catch {
    preferredProject = null;
  }
  if (preferredProject) {
    const matched = projects.find((p) => p.slug === preferredProject);
    if (matched) return matched;
  }

  return projects[0] ?? null;
}
