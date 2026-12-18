import { useNewRemoteSessionClientCallbackUrl } from "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js";
import { useSetup } from "./setup-context";
import {
  CallbackUrlStatus,
  CopyValue,
  ExternalAction,
  InProvider,
  Note,
  Section,
} from "./shared";

export function ThoughtSpotTask(): JSX.Element {
  const { s, live } = useSetup();
  const callbackQuery = useNewRemoteSessionClientCallbackUrl(
    undefined,
    undefined,
    { throwOnError: false },
  );
  const callbackUrl = s.saved
    ? live.callbackUrl
    : callbackQuery.data?.callbackUrl;

  return (
    <>
      <p className="mb-6">
        Register Speakeasy as an OAuth client in ThoughtSpot, then return here
        with the one-time client credentials.
      </p>
      <ExternalAction
        title="Open ThoughtSpot MCP clients"
        label="Open ThoughtSpot"
        href="https://agent.thoughtspot.app/clients"
      >
        <p>A ThoughtSpot administrator must register the client.</p>
      </ExternalAction>
      <Section title="Register the OAuth client">
        {callbackUrl ? (
          <CopyValue label="Callback URL" value={callbackUrl} />
        ) : (
          <CallbackUrlStatus
            label="callback URL"
            isError={!s.saved && callbackQuery.isError}
            retry={() => callbackQuery.refetch()}
          />
        )}
        <InProvider
          actions={[
            <>
              Select <strong>Register client</strong> and enter a recognizable
              name such as <strong>Speakeasy</strong>.
            </>,
            <>
              Paste the exact <strong>Callback URL</strong> shown above.
            </>,
            <>
              If you enter a <strong>ThoughtSpot instance URL</strong>, use the
              exact instance that people should access through this connection.
            </>,
            <>
              Set <strong>Token endpoint authentication method</strong> to
              <strong> client_secret_basic</strong>.
            </>,
            <>
              Leave <strong>Scope</strong> blank. Select the
              <strong> authorization_code</strong> and
              <strong> refresh_token</strong> grant types, and select
              <strong> code</strong> as the response type.
            </>,
            <>
              Register the client, then copy its <strong>Client ID</strong> and
              <strong>Client Secret</strong> before leaving the page.
            </>,
          ]}
        />
        <Note>
          ThoughtSpot shows the client secret only once. Keep this page open
          until you have pasted both values into Speakeasy on the next step.
          Speakeasy stores the secret only through its protected credential
          flow.
        </Note>
      </Section>
      <details className="mt-6">
        <summary>Why setup configures an authorization server</summary>
        <p className="mt-3">
          This MCP server does not currently publish protected-resource
          metadata. Speakeasy therefore creates a custom Authorization Server
          for <code>https://agent.thoughtspot.app</code> using
          <code> /authorize</code> and <code> /token</code>, then attaches a
          manual per-user client with the credentials you provide.
        </p>
      </details>
    </>
  );
}
