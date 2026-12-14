import { useNewRemoteSessionClientCallbackUrl } from "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js";
import { bambooHRGuide, bambooHRSubdomain } from "./bamboohr";
import { useSetup } from "./setup-context";
import {
  CallbackUrlStatus,
  CopyValue,
  ExternalAction,
  InProvider,
  Note,
  Section,
  SetupField,
} from "./shared";

export function BambooHRTask(): JSX.Element {
  const { s, live } = useSetup();
  const callback = useNewRemoteSessionClientCallbackUrl();
  const redirect = s.saved ? live.callbackUrl : callback.data?.callbackUrl;
  const subdomain = bambooHRSubdomain(s.values.bambooHRSubdomain);

  if (s.step === "enable")
    return (
      <>
        <ExternalAction
          title="Enable AI Connectors"
          label="Open BambooHR MCP guide"
          href={bambooHRGuide}
        >
          <p>
            BambooHR currently requires AI Connectors for its built-in Claude
            and ChatGPT connectors and recommends planning for this gate to
            apply to other MCP clients.
          </p>
        </ExternalAction>
        <InProvider
          actions={[
            <>
              In BambooHR, open <strong>Settings → Apps</strong>.
            </>,
            <>
              Enable <strong>AI Connectors</strong>.
            </>,
            <>
              Choose an audience that includes the people who will connect.
              Their existing BambooHR access levels continue to apply.
            </>,
          ]}
        />
      </>
    );

  if (s.step === "organization")
    return (
      <>
        <p>
          Enter the part before <strong>.bamboohr.com</strong> in your BambooHR
          account URL.
        </p>
        <SetupField
          field="bambooHRSubdomain"
          label="BambooHR subdomain"
          placeholder="your-subdomain"
        />
        {subdomain && (
          <CopyValue
            label="MCP server URL"
            value={`https://${subdomain}.bamboohr.com/api/mcp`}
          />
        )}
      </>
    );

  if (s.step === "app")
    return (
      <>
        <ExternalAction
          title="Create an OAuth app"
          label="Open BambooHR developer portal"
          href="https://developers.bamboohr.com/"
        >
          <p>Create an authorization-code OAuth app for Speakeasy.</p>
        </ExternalAction>
        <InProvider
          actions={[
            <>Create an OAuth app in the BambooHR developer portal.</>,
            <>
              Choose the <strong>authorization code</strong> grant.
            </>,
            <>Add the redirect URI below.</>,
            <>
              Request the <strong>mcp</strong>, <strong>offline_access</strong>,
              and entity scopes shown below.
            </>,
            <>
              Save the app, then keep its Client ID and Client Secret for the
              next step.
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
        <Section title="Choose least-privilege scopes">
          <SetupField
            field="bambooHREntityScopes"
            label="Entity scopes"
            placeholder="employees"
          />
          {s.configChanged && (
            <Note>
              Scopes changed. Apply this selection to your BambooHR OAuth app
              before continuing.
            </Note>
          )}
          <Note>
            Enter space-separated entity scopes selected by your BambooHR
            administrator. This setup always requests <strong>mcp</strong> and{" "}
            <strong>offline_access</strong>, then adds these entity scopes. The
            default <strong>employees</strong> scope supports the documented
            read-only <strong>get_employees_directory</strong> tool. Access
            still follows each signed-in person’s BambooHR permissions.
          </Note>
        </Section>
      </>
    );

  return <></>;
}
