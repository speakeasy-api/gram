import { useNewRemoteSessionClientCallbackUrl } from "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js";
import {
  netSuiteAccountId,
  netSuiteConnection,
  netSuiteGuide,
} from "./netsuite";
import { useSetup } from "./setup-context";
import {
  CallbackUrlStatus,
  CopyValue,
  ExternalAction,
  InProvider,
  Note,
  SetupField,
} from "./shared";

export function NetSuiteTask(): JSX.Element {
  const { s, live } = useSetup();
  const callback = useNewRemoteSessionClientCallbackUrl();
  const redirect = s.saved ? live.callbackUrl : callback.data?.callbackUrl;
  const accountId = netSuiteAccountId(s.values.netSuiteAccountId);
  const connection = netSuiteConnection(s.values);

  if (s.step === "prepare")
    return (
      <>
        <ExternalAction
          title="Prepare NetSuite for MCP"
          label="Open NetSuite MCP documentation"
          href={netSuiteGuide}
        >
          <p>
            Ask a NetSuite administrator to prepare the account and access role.
          </p>
        </ExternalAction>
        <InProvider
          actions={[
            <>
              Enable the <strong>Server SuiteScript</strong>,{" "}
              <strong>OAUTH 2.0</strong>, and <strong>REST Web Services</strong>{" "}
              account features.
            </>,
            <>
              Install the free <strong>MCP Standard Tools</strong> SuiteApp
              (Bundle ID <strong>522506</strong>).
            </>,
            <>
              Grant the role the <strong>MCP Server Connection</strong>,{" "}
              <strong>Log in using OAuth 2.0 Access Tokens</strong>, and{" "}
              <strong>REST Web Services</strong> permissions, then assign it to
              each person who will connect.
            </>,
          ]}
        />
      </>
    );

  if (s.step === "account")
    return (
      <>
        <p>
          Enter the domain-form account ID from the SuiteTalk URL under{" "}
          <strong>Setup → Company → Company Information → Company URLs</strong>.
          Sandbox and Release Preview underscores are normalized to hyphens.
        </p>
        <SetupField
          field="netSuiteAccountId"
          label="NetSuite account ID"
          placeholder="123456 or 123456-sb1"
        />
        {connection && (
          <CopyValue label="MCP server URL" value={connection.url} />
        )}
      </>
    );

  if (s.step === "app")
    return (
      <>
        <ExternalAction
          title="Create an OAuth integration record"
          label="Open NetSuite"
          href={accountId ? `https://${accountId}.app.netsuite.com` : undefined}
          disabled={!accountId}
          disabledReason="Enter a valid NetSuite account ID first."
        >
          <p>Create a public Authorization Code integration for Speakeasy.</p>
        </ExternalAction>
        <InProvider
          actions={[
            <>
              Open{" "}
              <strong>Setup → Integration → Manage Integrations → New</strong>.
            </>,
            <>
              Enable <strong>Authorization Code Grant</strong>, add the redirect
              URI below, and select <strong>Public Client</strong>. Public
              clients use PKCE and do not provide a client secret to Speakeasy.
            </>,
            <>
              Select only the <strong>NetSuite AI Connector Service</strong>
              OAuth 2.0 scope. Clear RESTlets, REST Web Services, SuiteAnalytics
              Connect, token-based authentication, and client credentials
              options.
            </>,
            <>
              Leave <strong>Dynamic Client Registration</strong> cleared, save,
              and copy the Client ID before leaving the one-time credential
              page.
            </>,
          ]}
        />
        {redirect ? (
          <CopyValue label="Redirect URI" value={redirect} />
        ) : (
          <CallbackUrlStatus
            label="redirect URI"
            isError={callback.isError}
            retry={() => callback.refetch()}
          />
        )}
        <Note>
          Use an organization-approved consent policy. NetSuite does not allow
          Never Ask for the NetSuite AI Connector Service scope.
        </Note>
      </>
    );

  return <></>;
}

export function NetSuiteCredentialInstructions(): JSX.Element {
  return (
    <InProvider
      actions={[
        <>
          Return to the credential page shown after saving the integration
          record.
        </>,
        <>
          Copy the <strong>Client ID</strong> below. Do not enter the displayed
          client secret; this public client uses PKCE and requests only the{" "}
          <strong>mcp</strong> scope.
        </>,
      ]}
    />
  );
}
