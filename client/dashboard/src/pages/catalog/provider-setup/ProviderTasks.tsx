import { BigQueryTask, BigQueryCredentialInstructions } from "./BigQueryTask";
import {
  ComputeEngineTask,
  ComputeEngineCredentialInstructions,
} from "./ComputeEngineTask";
import { AirtableTask } from "./AirtableTask";
import { HackerRankTask } from "./HackerRankTask";
import { GCAITask } from "./GCAITask";
import { OmniTask } from "./OmniTask";
import { ThoughtSpotTask } from "./ThoughtSpotTask";
import { PendoTask } from "./PendoTask";
import { PigmentTask } from "./PigmentTask";
import { OktaTask, OktaCredentialInstructions } from "./OktaTask";
import { BambooHRTask } from "./BambooHRTask";
import { NetSuiteTask, NetSuiteCredentialInstructions } from "./NetSuiteTask";
import { SalesforceTask } from "./SalesforceTask";
import {
  SnowflakeTask,
  SnowflakeCredentialInstructions,
} from "./SnowflakeTask";
import { useSetup } from "./setup-context";
import { names, orgValid } from "./state";
import type { ReactNode } from "react";
import { latticeScopes, scopesFor, setupPlanCopy } from "./provider-data";
import { Eye, Link, Settings2 } from "lucide-react";
import {
  AppChoice,
  CallbackUrlStatus,
  Choices,
  CopyValue,
  CopyAction,
  Correction,
  ExternalAction,
  InProvider,
  SetupField,
  Note,
  Section,
} from "./shared";
import { useNewRemoteSessionClientCallbackUrl } from "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js";
import { Alert } from "@/components/ui/Alert";
import { slackAppManifest, slackAppCreationUrl } from "./slack";
import { Card } from "@/components/ui/Card";
import { Button } from "@/components/ui/Button";
import { GitHubOrgField } from "./GitHubOrgField";

function Plan() {
  const { s } = useSetup();
  const copy = setupPlanCopy[s.provider];
  return (
    <>
      <Card className="h-auto bg-muted/10">
        <Card.Content className="grid grid-cols-[20px_minmax(0,1fr)] items-start gap-4">
          <Link className="mt-1 size-5" aria-hidden />
          <div>
            <h3 className="mb-4 text-lg font-normal">
              Let’s connect {names[s.provider]} to Speakeasy.
            </h3>
            <p>{copy.introduction}</p>
            <p className="mt-[18px]">{copy.requirements}</p>
          </div>
        </Card.Content>
      </Card>
      {s.provider === "snowflake" && (
        <details className="mt-6">
          <summary>Check permissions and region availability</summary>
          <p className="mt-3">
            You’ll need a security owner to grant access, a role that can create
            the MCP server if needed, and ACCOUNTADMIN or a delegated role with
            CREATE INTEGRATION for OAuth. These can be different people.
          </p>
          <p className="mt-3">
            This setup isn’t available in China or government regions. Each
            person will sign in using their own Snowflake account.
          </p>
        </details>
      )}
      {s.provider === "github" && (
        <details className="mt-6">
          <summary>Organization approval and SSO</summary>
          <p className="mt-3">
            If your organization restricts OAuth access, an owner will need to
            approve the app. If it enforces SSO, start your SSO session before
            authorizing the app.
          </p>
        </details>
      )}
      {s.provider === "slack" && (
        <details className="mt-6">
          <summary>Using an existing app or an IP allowlist?</summary>
          <p className="mt-3">
            Existing apps must be internal to your workspace or published in the
            Slack Marketplace. If your app uses an IP allowlist, ask your
            network administrator to add Speakeasy’s outbound addresses while
            keeping the restriction in place.
          </p>
        </details>
      )}
    </>
  );
}
function credentialInstructions(
  provider:
    | "slack"
    | "github"
    | "gc-ai"
    | "greenhouse"
    | "salesforce"
    | "lattice"
    | "bamboohr"
    | "airtable"
    | "hackerrank"
    | "omni"
    | "thoughtspot"
    | "pendo",
  existing: boolean,
): ReactNode[] {
  if (
    provider === "airtable" ||
    provider === "gc-ai" ||
    provider === "hackerrank" ||
    provider === "omni" ||
    provider === "thoughtspot" ||
    provider === "pendo"
  )
    return [];
  if (provider === "bamboohr")
    return [
      <>In the BambooHR developer portal, open your OAuth app.</>,
      <>
        Copy the <strong>Client ID</strong> and <strong>Client Secret</strong>.
      </>,
    ];
  if (provider === "lattice")
    return [
      <>
        In Lattice, open the MCP server you added and copy its{" "}
        <strong>Client ID</strong> below.
      </>,
      <>
        A client secret is optional in Lattice and isn’t needed for this setup.
      </>,
    ];
  if (provider === "salesforce")
    return [
      <>
        In Salesforce, open <strong>Agent Identity</strong>, select the
        registered agent, then open <strong>Consumer Key and Secret</strong>.
        Complete any verification prompt and copy both values below.
      </>,
    ];
  const copyCredentials = (
    <>
      Copy <strong>Client ID</strong> and <strong>Client Secret</strong> into
      the fields below.
    </>
  );
  if (provider === "slack")
    return [
      <>
        Open your app’s <strong>Basic Information → App Credentials</strong>.
      </>,
      copyCredentials,
    ];
  let secretInstruction = (
    <>
      Under <strong>Client secrets</strong>, select{" "}
      <strong>Generate a new client secret</strong>.
    </>
  );
  if (existing)
    secretInstruction = (
      <>
        Use your saved secret, or select{" "}
        <strong>Client secrets → Generate a new client secret</strong>.
      </>
    );
  return [
    <>Open your OAuth app’s settings.</>,
    secretInstruction,
    copyCredentials,
  ];
}
function Credentials() {
  const { s, dispatch, live } = useSetup();
  const saved = s.saved;
  const legacySalesforceClient =
    s.provider === "salesforce" &&
    saved &&
    live.savedTokenEndpointAuthMethod === "none";
  if (
    s.provider === "clay" ||
    s.provider === "omni" ||
    s.provider === "pendo" ||
    s.provider === "pigment"
  )
    return null;
  return (
    <>
      {s.provider === "netsuite" && s.errors.netSuiteAccountId && (
        <Alert variant="error">
          {s.errors.netSuiteAccountId}{" "}
          <Correction step="account">Review account</Correction>
        </Alert>
      )}
      {s.provider === "bamboohr" && s.errors.bambooHRSubdomain && (
        <Alert variant="error">
          {s.errors.bambooHRSubdomain}{" "}
          <Correction step="organization">Review account</Correction>
        </Alert>
      )}
      {s.provider === "bamboohr" && s.errors.bambooHREntityScopes && (
        <Alert variant="error">
          {s.errors.bambooHREntityScopes}{" "}
          <Correction step="app">Review entity scopes</Correction>
        </Alert>
      )}
      {s.provider === "okta" && (s.errors.oktaOrg || s.errors.oktaAppType) && (
        <Alert variant="error">
          Review your Okta configuration before saving credentials.{" "}
          <Correction step="organization">Review organization</Correction>
          {" · "}
          <Correction step="app">Review app type</Correction>
        </Alert>
      )}
      {s.provider === "salesforce" && s.errors.salesforceServer && (
        <Alert variant="error">
          {s.errors.salesforceServer}{" "}
          <Correction step="choices">Review connection choices</Correction>
        </Alert>
      )}
      {s.provider === "salesforce" && s.errors.salesforceDomain && (
        <Alert variant="error">
          {s.errors.salesforceDomain}{" "}
          <Correction step="salesforce-org">
            Review Salesforce domain
          </Correction>
        </Alert>
      )}
      {s.provider === "netsuite" ? (
        <NetSuiteCredentialInstructions />
      ) : s.provider === "okta" ? (
        <OktaCredentialInstructions />
      ) : s.provider === "snowflake" ? (
        <SnowflakeCredentialInstructions />
      ) : s.provider === "bigquery" ? (
        <BigQueryCredentialInstructions />
      ) : s.provider === "compute-engine" ? (
        <ComputeEngineCredentialInstructions />
      ) : (
        <InProvider
          actions={credentialInstructions(
            s.provider,
            s.values.appChoice === "existing",
          )}
        />
      )}
      {s.provider === "snowflake" && s.errors.host && (
        <Alert variant="error">
          {s.errors.host} <Correction step="account">Review account</Correction>
          {" · "}
          <Correction step="server">Review server details</Correction>
        </Alert>
      )}
      {legacySalesforceClient && (
        <Note>
          This saved Salesforce client uses the legacy Consumer Key-only flow.
          Select <strong>Update credentials</strong> to replace it with
          registered-agent credentials.
        </Note>
      )}
      <SetupField
        field="clientId"
        label={s.provider === "salesforce" ? "Consumer Key" : "Client ID"}
        disabled={saved}
        value={saved ? (live.savedClientId ?? "") : undefined}
        placeholder={
          s.provider === "salesforce" ? "Paste Consumer Key" : "Paste Client ID"
        }
      />
      {!legacySalesforceClient &&
        s.provider !== "lattice" &&
        s.provider !== "netsuite" &&
        !(s.provider === "okta" && s.values.oktaAppType === "native") && (
          <SetupField
            field="clientSecret"
            label={
              s.provider === "salesforce" ? "Consumer Secret" : "Client Secret"
            }
            disabled={saved}
            value={saved ? "••••••••" : undefined}
            placeholder={
              s.provider === "salesforce"
                ? "Paste Consumer Secret"
                : "Paste Client Secret"
            }
          />
        )}
      {saved && (
        <div className="mt-5 flex justify-end">
          <Button
            variant="secondary"
            onClick={() => {
              live.changeField({
                field: "clientId",
                value: live.savedClientId ?? "",
              });
              live.changeField({ field: "clientSecret", value: "" });
              dispatch({
                type: "connection",
                saved: false,
                authorized: false,
                tested: false,
              });
            }}
          >
            <Button.Text>Update credentials</Button.Text>
          </Button>
        </div>
      )}
    </>
  );
}
function ClayTask() {
  return (
    <>
      <p className="mb-6">
        Clay controls dynamically registered clients with a workspace policy.
        Speakeasy uses Clay’s standard dynamic client registration, so you do
        not register a client manually.
      </p>
      <ExternalAction
        title="Open Clay"
        label="Open Clay"
        href="https://app.clay.com"
      >
        <p>Ask a Clay workspace admin to review the MCP client policy.</p>
      </ExternalAction>
      <InProvider
        actions={[
          <>
            From the Clay homepage sidebar, open <strong>Agent users</strong>,
            then
            <strong> Allowed MCP clients</strong>.
          </>,
          <>
            Find the <strong>Unknown</strong> policy. This policy applies to
            clients created through dynamic client registration.
          </>,
          <>
            Turn on <strong>Unknown</strong> clients.
          </>,
        ]}
      />
      <Note>
        If you are not a Clay admin, ask one to check this setting. Disabling
        the Unknown policy blocks both new sign-ins and token refresh for
        dynamically registered clients. If a connection stops working, have an
        admin allow the policy again, then return here and sign in again. Read{" "}
        <a
          href="https://university.clay.com/docs/connect-to-clay-mcp"
          target="_blank"
          rel="noopener noreferrer"
        >
          Clay’s MCP policy and registration guidance ↗
        </a>
        .
      </Note>
      <Section title="Automatic registration">
        <p>
          The catalogue install registers a Clay client automatically or reuses
          a matching enabled credential for this endpoint. A disabled credential
          or one for another endpoint is not reused. Turn on a matching disabled
          credential before creating another one.
        </p>
        <p>
          Clay limits registration per source IP to a burst of four requests,
          with ten requests refilling per hour. If registration returns 429,
          wait for the duration in <code>Retry-After</code> before trying again.
          Do not repeatedly create credentials.
        </p>
      </Section>
    </>
  );
}

function exactRedirectPattern(callbackUrl: string): string {
  return `^${callbackUrl.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`;
}

function GreenhouseTask() {
  const { s, live } = useSetup();
  const callbackQuery = useNewRemoteSessionClientCallbackUrl(
    undefined,
    undefined,
    { throwOnError: false },
  );
  const callbackUrl = s.saved
    ? live.callbackUrl
    : callbackQuery.data?.callbackUrl;
  const redirectPattern = callbackUrl
    ? exactRedirectPattern(callbackUrl)
    : undefined;

  return (
    <>
      <p className="mb-6">
        Speakeasy sets up the OAuth client automatically. Before anyone signs
        in, a Greenhouse Site Admin must allow this client and its redirect URL
        pattern.
      </p>
      <ExternalAction
        title="Open Greenhouse setup instructions"
        label="Open Greenhouse setup instructions"
        href="https://support.greenhouse.io/hc/en-us/articles/52096319906971-Set-up-Greenhouse-MCP-with-supported-AI-tools"
      >
        <p>
          Open the official instructions, then configure the client in
          Greenhouse.
        </p>
      </ExternalAction>
      <InProvider
        actions={[
          <>
            As a Site Admin, open{" "}
            <strong>Dev Center → MCP Access → Clients</strong>.
          </>,
          <>
            Add a client for <strong>Speakeasy</strong> and use the exact-match
            redirect URL pattern shown below.
          </>,
          <>
            Review your organization&apos;s existing scopes in{" "}
            <strong>Dev Center → MCP Access</strong>. These settings apply
            across the organization, so changing them can affect other MCP
            clients. You do not need to change any scopes to use{" "}
            <strong>Test connection</strong>.
          </>,
        ]}
      />
      <Section title="Register the redirect URL pattern">
        <p className="mb-4">
          Copy this generated pattern into Greenhouse. It is anchored to the
          callback URL supplied by this setup flow.
        </p>
        {redirectPattern ? (
          <CopyValue label="Redirect URL pattern" value={redirectPattern} />
        ) : (
          <CallbackUrlStatus
            label="redirect URL pattern"
            isError={callbackQuery.isError}
            retry={() => callbackQuery.refetch()}
          />
        )}
      </Section>
      <Note>
        Each person signs in with their own Greenhouse account. A Site Admin
        controls which scopes the client can request in Greenhouse.
      </Note>
    </>
  );
}

function LatticeTask() {
  const { s, live } = useSetup();
  const callbackQuery = useNewRemoteSessionClientCallbackUrl(
    undefined,
    undefined,
    { throwOnError: false },
  );
  const redirectUrl = s.saved
    ? live.callbackUrl
    : callbackQuery.data?.callbackUrl;

  return (
    <>
      <InProvider
        actions={[
          <>
            As an Integrations Admin, go to{" "}
            <strong>Admin → Platform → MCP Server</strong>.
          </>,
          <>
            Select <strong>Add MCP Server</strong>.
          </>,
          <>
            Copy the generated <strong>Client ID</strong>. You won’t need the
            optional client secret.
          </>,
          <>
            Select <strong>Done, I&apos;ve copied my credentials</strong>.
          </>,
        ]}
      />
      <Section title="Register the callback URL">
        <p className="mb-4">
          Paste this exact URL into Lattice. An incorrect redirect URL is the
          most common cause of sign-in failures.
        </p>
        {redirectUrl ? (
          <CopyValue label="Redirect URL" value={redirectUrl} />
        ) : (
          <CallbackUrlStatus
            label="redirect URL"
            isError={callbackQuery.isError}
            retry={() => callbackQuery.refetch()}
          />
        )}
        <InProvider
          actions={[
            <>
              Paste the exact <strong>Redirect URL</strong> shown above.
            </>,
            <>
              Select <strong>Add</strong>.
            </>,
            <>
              Select <strong>Complete</strong>.
            </>,
          ]}
        />
        <Note>
          Lattice integrations are disabled by default. Check whether the custom
          connection needs approval under{" "}
          <strong>Admin → Platform → MCP Integrations</strong>. If the Speakeasy
          custom connection appears in the AI-client list, open its dropdown and
          select <strong>Allowed</strong>. Only a Lattice admin can change this
          setting.
        </Note>
      </Section>
      <details className="mt-6">
        <summary>OAuth scopes requested during sign-in</summary>
        <p className="mt-3">
          Each person signs in with their own Lattice credentials, and their
          existing permissions apply.
        </p>
        <ul className="mt-3 list-disc pl-5 font-mono text-sm">
          {latticeScopes.map((scope) => (
            <li key={scope}>{scope}</li>
          ))}
        </ul>
      </details>
    </>
  );
}

function GitHubTask() {
  const { s, live } = useSetup(),
    existing = s.values.appChoice === "existing";
  const callbackQuery = useNewRemoteSessionClientCallbackUrl(
    undefined,
    undefined,
    { throwOnError: false },
  );
  const redirectUrl = s.saved
    ? live?.callbackUrl
    : callbackQuery.data?.callbackUrl;
  if (s.step === "organization")
    return (
      <>
        <p>
          We’ll use this organization to open its OAuth app settings on
          github.com.
        </p>
        <GitHubOrgField />
      </>
    );
  const directory = orgValid(s)
    ? `https://github.com/organizations/${encodeURIComponent(s.values.org.trim())}/settings/applications`
    : "https://github.com/settings/organizations";
  return (
    <>
      <AppChoice />
      <div className="mt-7 min-w-0">
        <ExternalAction
          title={
            existing
              ? "Open an existing GitHub OAuth app"
              : "Create a new GitHub OAuth app"
          }
          label="Open GitHub settings"
          href={directory}
        />
        <InProvider
          actions={[
            existing ? (
              <>Choose the existing OAuth app you want to use.</>
            ) : (
              <>
                Select <strong>New OAuth app</strong>.
              </>
            ),
          ]}
        />
      </div>
      <Section
        title={existing ? "Check the callback URL" : "Configure the app"}
      >
        {!existing && (
          <>
            <CopyValue
              label="Application name"
              value="Speakeasy AI Control Plane – GitHub MCP"
            />
            <CopyValue label="Homepage URL" value="https://www.speakeasy.com" />
          </>
        )}
        {redirectUrl ? (
          <CopyValue label="Authorization callback URL" value={redirectUrl} />
        ) : (
          <CallbackUrlStatus
            label="authorization callback URL"
            isError={callbackQuery.isError}
            retry={() => callbackQuery.refetch()}
          />
        )}
        <InProvider
          actions={[
            existing ? (
              <>
                Set <strong>Authorization callback URL</strong> to the value
                above.
              </>
            ) : (
              <>
                Enter the values above in <strong>Application name</strong>,{" "}
                <strong>Homepage URL</strong>, and{" "}
                <strong>Authorization callback URL</strong>.
              </>
            ),
            <>
              Leave <strong>Enable Device Flow</strong> off.
            </>,
          ]}
        />
      </Section>
    </>
  );
}
function SlackTask({ serverName }: { serverName: string }) {
  const { s, live } = useSetup(),
    existing = s.values.appChoice === "existing" || s.returnToTest;
  const callbackQuery = useNewRemoteSessionClientCallbackUrl(
    undefined,
    undefined,
    { throwOnError: false },
  );
  const redirectUrl = s.saved
    ? live.callbackUrl
    : callbackQuery.data?.callbackUrl;
  const scopes = scopesFor(s);
  const appManifest = redirectUrl
    ? slackAppManifest(scopes, redirectUrl, serverName)
    : undefined;
  const manifest = appManifest
    ? JSON.stringify(appManifest, null, 2)
    : undefined;
  return (
    <>
      {!s.returnToTest && <AppChoice />}
      <Choices
        field="access"
        label="Select Slack permissions"
        className="mb-2"
        options={[
          {
            value: "all",
            title: "Read, search, and write",
            description:
              "Read and search Slack, send messages, and create or update content.",
            icon: Settings2,
          },
          {
            value: "read",
            title: "Read and search only",
            description:
              "Read and search messages, files, channels, and people.",
            icon: Eye,
          },
        ]}
      />
      <p>Access is limited to each person’s existing permissions.</p>
      <details className="mt-3 mb-8" open={existing || undefined}>
        <summary>
          {existing
            ? "User-token scopes to configure in Slack"
            : "Review individual permissions"}
        </summary>
        <div className="mt-4 flex flex-wrap gap-2">
          {scopes.map((scope) => (
            <code className="bg-muted px-2 py-1 text-xs" key={scope}>
              {scope}
            </code>
          ))}
        </div>
      </details>
      {s.configChanged && (
        <Note>
          Permissions changed. Apply the same selection in Slack before
          continuing.
        </Note>
      )}
      <ExternalAction
        title={
          existing
            ? "Open Slack apps"
            : "Create a Slack app with the permissions you selected above."
        }
        label={existing ? "Open Slack apps" : "Create Slack app"}
        href={
          existing
            ? "https://api.slack.com/apps"
            : appManifest
              ? slackAppCreationUrl(appManifest)
              : undefined
        }
        disabled={!existing && !appManifest}
      >
        {existing && <p>Open the app you want to configure.</p>}
      </ExternalAction>
      {!redirectUrl && (
        <CallbackUrlStatus
          label="redirect URL"
          isError={callbackQuery.isError}
          retry={() => callbackQuery.refetch()}
        />
      )}
      <InProvider
        actions={
          existing
            ? [
                <>
                  Open your app’s <strong>Agents</strong> page.
                </>,
                <>
                  Turn on{" "}
                  <strong>Slack Model Context Protocol (MCP) Server</strong>.
                </>,
              ]
            : [
                <>Choose your workspace.</>,
                <>Review the prefilled settings.</>,
                <>Create the app.</>,
              ]
        }
      />
      {existing ? (
        <Section title="OAuth permissions and redirect URL">
          <InProvider
            actions={[
              <>
                Open <strong>OAuth &amp; Permissions</strong>.
              </>,
              <>
                Set the user-token scopes to the list above, removing any
                others.
              </>,
              <>
                Under <strong>Redirect URLs</strong>, add the address below.
              </>,
              <>Save the redirect URL.</>,
            ]}
          />
          {redirectUrl && (
            <CopyValue label="Redirect URL" value={redirectUrl} hideLabel />
          )}
          <p className="mt-4">
            Changing permissions may require reinstalling or approving the app
            again.
          </p>
        </Section>
      ) : (
        <details className="mt-6">
          <summary>Can’t use the creation link? Set up manually</summary>
          <InProvider
            actions={[
              <>
                Select <strong>Create New App → From a manifest</strong>.
              </>,
              <>Choose your workspace.</>,
              <>Paste the JSON below and create the app.</>,
            ]}
          />
          {manifest && (
            <>
              <pre className="my-4 border bg-muted p-4 font-mono text-[13px] whitespace-pre-wrap wrap-anywhere">
                {manifest}
              </pre>
              <CopyAction value={manifest} label="Copy app JSON" />
            </>
          )}
        </details>
      )}
    </>
  );
}

export function ProviderTask({
  serverName,
}: {
  serverName: string;
}): JSX.Element {
  const { s } = useSetup();
  if (s.step === "begin") return <Plan />;
  if (s.step === "credentials") return <Credentials />;
  if (s.provider === "bigquery") return <BigQueryTask />;
  if (s.provider === "compute-engine") return <ComputeEngineTask />;
  if (s.provider === "airtable") return <AirtableTask />;
  if (s.provider === "hackerrank") return <HackerRankTask />;
  if (s.provider === "gc-ai") return <GCAITask />;
  if (s.provider === "omni") return <OmniTask />;
  if (s.provider === "thoughtspot") return <ThoughtSpotTask />;
  if (s.provider === "pendo") return <PendoTask />;
  if (s.provider === "pigment") return <PigmentTask />;
  if (s.provider === "okta") return <OktaTask />;
  if (s.provider === "netsuite") return <NetSuiteTask />;
  if (s.provider === "bamboohr") return <BambooHRTask />;
  if (s.provider === "snowflake") return <SnowflakeTask />;
  if (s.provider === "salesforce") return <SalesforceTask />;
  if (s.provider === "github") return <GitHubTask />;
  if (s.provider === "clay") return <ClayTask />;
  if (s.provider === "greenhouse") return <GreenhouseTask />;
  if (s.provider === "lattice") return <LatticeTask />;
  return <SlackTask serverName={serverName} />;
}
