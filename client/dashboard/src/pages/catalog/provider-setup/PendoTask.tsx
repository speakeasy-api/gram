import { ExternalAction, InProvider, Note, Section, Choices } from "./shared";
import { useSetup } from "./setup-context";
import { pendoConnection, pendoRegions } from "./pendo";
import { MapPin } from "lucide-react";

export function PendoTask(): JSX.Element {
  const { s } = useSetup();
  const connection = pendoConnection(s.values);

  if (s.step === "region")
    return (
      <>
        <p className="mb-6">
          Choose the region whose hostname matches the URL you use to sign in to
          Pendo. Subscriptions and user accounts are isolated by region.
        </p>
        <Choices
          field="pendoRegion"
          label="Pendo region"
          options={pendoRegions.map((region) => ({
            value: region.id,
            title: region.name,
            description: region.host,
            icon: MapPin,
          }))}
        />
        {connection && (
          <Note>
            This connection will use <strong>{connection.url}</strong>.
          </Note>
        )}
      </>
    );

  return (
    <>
      <p className="mb-6">
        A Pendo subscription admin must enable read-only MCP access before
        anyone signs in. Keep write tools off so this connection cannot change
        Pendo data.
      </p>
      <ExternalAction
        title="Open Pendo MCP instructions"
        label="Open Pendo MCP instructions"
        href="https://support.pendo.io/hc/en-us/articles/41102236924955-Connect-to-the-Pendo-MCP-server"
      >
        <p>Open Pendo’s official connection guide in a new tab.</p>
      </ExternalAction>
      <InProvider
        actions={[
          <>
            As a subscription admin, open{" "}
            <strong>Settings → Subscription settings → AI access</strong>.
          </>,
          <>
            Turn on <strong>Pendo MCP server (read-only tools)</strong>.
          </>,
          <>
            Leave <strong>Pendo MCP server (write tools)</strong> off.
          </>,
        ]}
      />
      <Section title="Continue with automatic OAuth">
        <p>
          Speakeasy uses Pendo’s automatic OAuth registration. The catalogue
          install normally configures a Client ID Metadata Document (CIMD), so
          there is no client ID, client secret, callback URL, or manually
          entered scope to provide. Each person signs in with their own Pendo
          account and keeps their existing Pendo permissions.
        </p>
      </Section>
      <Note>
        The connection test initializes the server and lists its available tools
        without invoking any tool. It cannot create, update, or delete Pendo
        data.
      </Note>
    </>
  );
}
