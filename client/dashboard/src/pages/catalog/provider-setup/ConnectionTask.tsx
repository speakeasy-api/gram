import { Link } from "react-router";
import { useSetup } from "./setup-context";
import { Fragment, type ReactNode } from "react";
import { SquareCheck, SquareDashed } from "lucide-react";
import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { names, ready } from "./state";
import { Correction } from "./shared";
const usesAutomaticRegistration = (provider: string) =>
  provider === "clay" ||
  provider === "greenhouse" ||
  provider === "airtable" ||
  provider === "hackerrank" ||
  provider === "omni" ||
  provider === "pendo";

function LiveConnectionError() {
  const { s, live } = useSetup();
  return (
    <>
      <p>{live.error}</p>
      {live.errorStep === "signin" && (
        <p>Select Try again on the {names[s.provider]} sign-in row.</p>
      )}
      {s.provider === "github" && (
        <>
          <Correction step="credentials">Review credentials</Correction>
          {" · "}
          <Correction step="app">Review app settings</Correction>
          <details className="mt-3">
            <summary>Review organization approval</summary>
            <p>
              Open your authorized OAuth apps, choose this app, and next to{" "}
              {s.values.org} select Request access → Request approval from
              owners. An organization owner approves it in Settings →
              Third-party Access → OAuth app policy → Review → Grant access.
            </p>
            <a
              href="https://github.com/settings/applications"
              target="_blank"
              rel="noopener noreferrer"
            >
              Open GitHub application settings ↗
            </a>
            <p>Sign in again and retry the connection test.</p>
          </details>
          <details className="mt-3">
            <summary>Review SSO sign-in</summary>
            <p>
              Sign in to {s.values.org} through your organization’s identity
              provider, then sign in to GitHub again.
            </p>
            <a
              href={`https://github.com/${encodeURIComponent(s.values.org.trim())}`}
              target="_blank"
              rel="noopener noreferrer"
            >
              Open organization ↗
            </a>
          </details>
        </>
      )}
      {s.provider === "omni" && (
        <>
          <Correction step="access">Review Omni settings</Correction>
          <p>
            Ask an Organization Admin to confirm that Enable AI, MCP server, and
            Omni Agent for query and AI tools are turned on, then{" "}
            {live.errorStep === "signin"
              ? "sign out of Omni, sign in to the intended organization, select Try again, and confirm it on Omni’s new authorization page."
              : live.recovery === "signin"
                ? "sign out of Omni, sign in to the intended organization, confirm it on Omni’s authorization page, and then sign in again before retrying the connection test."
                : "retry the connection test."}
          </p>
        </>
      )}
      {s.provider === "pendo" && (
        <>
          <Correction step="region">Review Pendo region</Correction>
          {" · "}
          <Correction step="access">Review Pendo access</Correction>
          <p>
            Ask a subscription admin to confirm that read-only MCP tools are on
            and write tools are off, then sign in again and retry the connection
            test. The test lists tools without invoking them.
          </p>
        </>
      )}
      {s.provider === "hackerrank" && (
        <>
          <Correction step="access">Review HackerRank access</Correction>
          <p>
            Ask your HackerRank account manager to confirm that MCP is enabled
            for your account, then{" "}
            {live.recovery === "signin"
              ? "sign in again and retry the connection test."
              : "retry the connection test."}
          </p>
        </>
      )}
      {s.provider === "airtable" && (
        <>
          <Correction step="access">Review Airtable access</Correction>
          <p>
            If Airtable says the integration is blocked, ask an admin to
            allowlist the Client ID shown in the access step. Then select Sign
            in again and retry the connection test.
          </p>
          <p>
            If sign-in succeeds but a base is missing, the integration is not
            blocked. In your Airtable user profile, open Integrations →
            Third-party integrations and update the integration’s selected
            resources. Ask a base owner for access only if you cannot select the
            base or interface, then retry the test.
          </p>
        </>
      )}
      {s.provider === "greenhouse" && (
        <>
          <Correction step="client">Review Greenhouse client access</Correction>
          <p>
            Ask a Site Admin to confirm the client, redirect URL pattern, and
            scopes in Dev Center, then sign in again.
          </p>
        </>
      )}
      {s.provider === "clay" && (
        <>
          <Correction step="access">Review Clay’s MCP client policy</Correction>
          <p>
            Ask a Clay admin to allow Unknown clients, then sign in again. The
            policy applies to dynamically registered clients and can block both
            sign-in and token refresh.
          </p>
        </>
      )}
      {s.provider === "bamboohr" && (
        <>
          <Correction step="enable">Review AI Connectors</Correction>
          {" · "}
          <Correction step="organization">Review account</Correction>
          {" · "}
          <Correction step="app">Review app settings</Correction>
          {" · "}
          <Correction step="credentials">Review credentials</Correction>
        </>
      )}
      {s.provider === "okta" && (
        <>
          <Correction step="organization">Review organization</Correction>
          {" · "}
          <Correction step="app">Review app settings</Correction>
          {" · "}
          <Correction step="permissions">
            Review scopes and assignments
          </Correction>
          {" · "}
          <Correction step="credentials">Review credentials</Correction>
        </>
      )}
      {s.provider === "salesforce" && (
        <>
          <Correction step="choices">Review connection</Correction>
          {" · "}
          <Correction step="credentials">Review credentials</Correction>
          {s.values.integration === "native" && (
            <>
              {" · "}
              <Correction step="activation">
                Review server activation
              </Correction>
            </>
          )}
        </>
      )}
      {live.recovery === "signin" && (
        <Button variant="secondary" size="sm" onClick={live.signIn}>
          <Button.Text>Sign in again ↗</Button.Text>
        </Button>
      )}
      {s.provider === "slack" && live.recovery === "credentials" && (
        <Correction step="credentials">Review credentials</Correction>
      )}
      {live.recovery === "permissions" && (
        <Correction step="app">Review Slack permissions</Correction>
      )}
      {live.recovery === "settings" && (
        <Link to={live.settingsHref ?? "../settings#authentication"}>
          Open identity settings
        </Link>
      )}
      {live.recovery === "availability" && (
        <Link to={live.availabilityHref ?? "../settings#settings-general"}>
          Open Availability settings
        </Link>
      )}
    </>
  );
}

export function ConnectionTask(): JSX.Element {
  const { s, dispatch, live } = useSetup();
  const available = ready(s);
  const automaticRegistration = usesAutomaticRegistration(s.provider);
  type Row = {
    label: string;
    done: boolean;
    status: string;
    action: string;
    available: boolean;
    step?: string;
    run?: () => void;
    pending?: boolean;
    hint?: string;
    error?: ReactNode;
  };
  const rows: Row[] = [
    {
      label: automaticRegistration
        ? "Automatic registration"
        : "App credentials",
      done: s.saved,
      status: automaticRegistration ? "Ready" : "Saved",
      action: automaticRegistration
        ? "Waiting for registration"
        : "Enter credentials",
      available: !automaticRegistration,
      step: automaticRegistration ? undefined : "credentials",
      hint: automaticRegistration
        ? s.provider === "omni"
          ? "The catalogue install configures sign-in automatically."
          : "The catalogue install registers the client automatically."
        : undefined,
      error:
        automaticRegistration && !s.saved ? (
          <>
            <p>
              No enabled {names[s.provider]} credential is ready. Open identity
              settings to enable a matching credential or add one, then return
              to Setup.
            </p>
            <Link to={live.settingsHref ?? "../settings#authentication"}>
              Open identity settings
            </Link>
          </>
        ) : undefined,
    },
    {
      label: `${names[s.provider]} sign-in`,
      done: s.authorized,
      status: "Signed in",
      action:
        live.error && live.errorStep === "signin" ? "Try again ↗" : "Sign in ↗",
      available,
      run: live.signIn,
      pending: live.pending === "signin",
      hint: "Save your connection credentials first.",
      error:
        live.error && live.errorStep === "signin" ? (
          <LiveConnectionError />
        ) : undefined,
    },
    {
      label: "Connection test",
      done: s.tested,
      status: "Passed",
      action:
        live.error && live.errorStep === "test"
          ? "Test again"
          : "Test connection",
      available: available && s.authorized,
      run: live.testConnection,
      pending: live.pending === "test",
      hint: `Sign in to ${names[s.provider]} first.`,
      error:
        live.error && live.errorStep === "test" ? (
          <LiveConnectionError />
        ) : undefined,
    },
  ];
  return (
    <>
      <table
        className="w-full border-collapse [&_tr>td:first-child]:pl-4"
        aria-label={`${names[s.provider]} connection actions`}
      >
        <tbody>
          {rows.map((row, index) => {
            const Icon = row.done ? SquareCheck : SquareDashed;
            return (
              <Fragment key={row.label}>
                <tr className={index === rows.length - 1 ? "" : "border-b"}>
                  <td
                    className={`py-8 pr-3 align-top ${index === 0 ? "pt-0" : ""} ${index === rows.length - 1 && !row.error ? "pb-0" : ""}`}
                  >
                    <div className="flex min-h-9 items-center gap-2.5 py-1.5 text-base">
                      <Icon
                        aria-hidden
                        className={`size-6 shrink-0 ${row.done ? "text-default-success" : "text-muted-foreground"}`}
                      />
                      <span>{row.label}</span>
                    </div>
                    {!row.done && !row.available && (
                      <p className="text-[13px] text-muted-foreground lg:ml-[34px]">
                        {row.hint}
                      </p>
                    )}
                  </td>
                  <td
                    className={`py-8 text-right align-top ${index === 0 ? "pt-0" : ""} ${index === rows.length - 1 && !row.error ? "pb-0" : ""}`}
                  >
                    {row.done ? (
                      <span className="flex h-9 items-center justify-end text-[13px] leading-none text-default-success">
                        {row.status}
                      </span>
                    ) : (
                      <Button
                        variant="secondary"
                        disabled={!row.available || !!live.pending}
                        onClick={() =>
                          row.step
                            ? dispatch({
                                type: "goto",
                                step: row.step,
                                correction: true,
                              })
                            : row.run?.()
                        }
                      >
                        {row.pending && live.pending === "signin"
                          ? `Waiting for ${names[s.provider]}…`
                          : row.pending && live.pending === "test"
                            ? "Testing…"
                            : row.action}
                      </Button>
                    )}
                    {row.pending && live.pending === "signin" && (
                      <Button variant="tertiary" onClick={live.cancelSignIn}>
                        <Button.Text>Cancel sign-in</Button.Text>
                      </Button>
                    )}
                  </td>
                </tr>
                {row.error && (
                  <tr>
                    <td colSpan={2} className="pb-8">
                      <Alert
                        variant="error"
                        className="[&_p]:mb-2.5 [&_p:last-child]:mb-0"
                      >
                        {row.error}
                      </Alert>
                    </td>
                  </tr>
                )}
              </Fragment>
            );
          })}
          {live.toolCount != null && s.tested && (
            <>
              <tr>
                <td colSpan={2} className="pt-5 text-sm text-muted-foreground">
                  Connected · {live.toolCount}{" "}
                  {live.toolCount === 1 ? "tool" : "tools"} discovered. No tools
                  were run.
                </td>
              </tr>
              {(s.provider === "bigquery" ||
                s.provider === "compute-engine") && (
                <tr>
                  <td
                    colSpan={2}
                    className="pt-3 text-sm text-muted-foreground"
                  >
                    {s.provider === "bigquery" ? (
                      <>
                        This test discovers tools but does not verify access to
                        your Google Cloud project. In your connected MCP client,
                        run <code>list_dataset_ids</code> with the intended
                        project ID as <code>projectId</code>. If the call
                        succeeds with an empty list, no datasets were visible.
                        Check that a known dataset appears before relying on the
                        IAM grants.
                      </>
                    ) : (
                      <>
                        This test discovers tools but does not verify access to
                        your Google Cloud project. Confirm that the connecting
                        person has the MCP Tool User role and the Compute Engine
                        IAM permissions required for their intended operations.
                      </>
                    )}
                  </td>
                </tr>
              )}
            </>
          )}
        </tbody>
      </table>
    </>
  );
}
