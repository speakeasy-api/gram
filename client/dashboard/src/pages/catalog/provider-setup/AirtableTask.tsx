import { useSetup } from "./setup-context";
import { CopyValue, ExternalAction, InProvider, Note, Section } from "./shared";

export function AirtableTask(): JSX.Element {
  const { live } = useSetup();

  return (
    <>
      <p className="mb-6">
        Speakeasy registers this connection with Airtable automatically using
        dynamic client registration (DCR). You do not need to create an OAuth
        app or turn off your organization’s integration restrictions.
      </p>
      <ExternalAction
        title="Open Airtable admin settings"
        label="Open Airtable"
        href="https://airtable.com/admin"
      >
        <p>
          If your organization restricts third-party integrations, ask an
          Airtable admin to allow this integration before you sign in.
        </p>
      </ExternalAction>
      <Section title="Allow the integration">
        {live.savedClientId ? (
          <CopyValue label="Client ID" value={live.savedClientId} />
        ) : (
          <p>
            No enabled Airtable DCR credential is attached yet. Select Continue
            to check the connection and open Sign-in settings if it needs
            recovery.
          </p>
        )}
        <InProvider
          actions={[
            <>
              Open{" "}
              <strong>
                Admin Panel → Settings → Integrations &amp; development → Third
                party integration allowlist
              </strong>
              .
            </>,
            <>
              Select <strong>Allow integration</strong>.
            </>,
            <>
              Paste the <strong>Client ID</strong> shown above, then select
              <strong> Save</strong>.
            </>,
          ]}
        />
      </Section>
      <Note>
        This allowlist controls whether people can sign in to the integration;
        it does not grant access to Airtable data. Each person still signs in
        with their own Airtable account, and the connection can only use bases,
        interfaces, and actions that person can access. If sign-in succeeds but
        a base is missing, first open the Airtable user profile, then
        Integrations → Third-party integrations, and update the integration’s
        selected resources. Ask a base owner for access only if the person
        cannot select that base or interface.
      </Note>
      <details className="mt-6">
        <summary>Why this connection uses DCR</summary>
        <p className="mt-3">
          Airtable also advertises Client ID Metadata Documents (CIMD), but
          Airtable documents that CIMD authorization can fail with an invalid
          client_id or mismatched redirect_uri error. New credentials created
          during setup use DCR.
        </p>
        <a
          href="https://support.airtable.com/articles/9897799762-using-the-airtable-mcp-server"
          target="_blank"
          rel="noopener noreferrer"
        >
          Read Airtable’s MCP setup and troubleshooting guide ↗
        </a>
      </details>
    </>
  );
}
