import { useNewRemoteSessionClientCallbackUrl } from "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js";
import { ShieldCheck, ShieldCog } from "lucide-react";
import { Alert } from "@/components/ui/Alert";
import { useSetup } from "./setup-context";
import {
  CallbackUrlStatus,
  Choices,
  Correction,
  CopyValue,
  ExternalAction,
  InProvider,
  Note,
  Section,
  SetupGroup,
  SetupField,
} from "./shared";
import {
  salesforceConnection,
  salesforceServers,
  salesforceMyDomain,
} from "./salesforce";

/** Provider instructions follow the current published Salesforce setup guide. */
export function SalesforceTask(): JSX.Element {
  const { s, live } = useSetup();
  const connection = salesforceConnection(s.values);
  const invalidDomain =
    s.values.salesforceDomain.trim() &&
    !salesforceMyDomain(s.values.salesforceDomain, s.values.environment);
  const domainCorrection = invalidDomain ? (
    <Alert variant="error">
      Enter a valid Salesforce domain for the selected org type.{" "}
      <Correction step="salesforce-org">Review Salesforce domain</Correction>
    </Alert>
  ) : null;
  const callback = useNewRemoteSessionClientCallbackUrl(undefined, undefined, {
    throwOnError: false,
  });
  const redirectUrl = callback.data?.callbackUrl;
  const server = salesforceServers.find(
    (item) => item.id === s.values.salesforceServer,
  );

  switch (s.step) {
    case "choices":
      return (
        <>
          <Choices
            field="environment"
            label="Salesforce org type"
            options={[
              {
                value: "production",
                title: "Production",
                description: "Connect your live Salesforce org.",
                icon: ShieldCheck,
              },
              {
                value: "sandbox",
                title: "Sandbox",
                description: "Connect a Salesforce testing org.",
                icon: ShieldCog,
              },
            ]}
          />
          <SetupGroup
            label="Salesforce server"
            labelId="salesforce-server-label"
          >
            <select
              id="salesforce-server"
              aria-labelledby="salesforce-server-label"
              className="h-10 w-full border bg-background px-3"
              value={s.values.salesforceServer}
              onChange={(event) =>
                live.changeField({
                  field: "salesforceServer",
                  value: event.target.value,
                })
              }
            >
              {salesforceServers.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.title}
                </option>
              ))}
            </select>
            <p className="mt-3">{server?.description}</p>
            {!!server?.prerequisites.length && (
              <Section title="Before you connect">
                <ul className="list-disc pl-5">
                  {server.prerequisites.map((requirement) => (
                    <li key={requirement}>{requirement}</li>
                  ))}
                </ul>
              </Section>
            )}
          </SetupGroup>
          {s.values.salesforceServer === "headless-360" && (
            <Alert variant="warning">
              Salesforce will retire Headless 360 on March 8, 2027. Migrate to
              the Salesforce MCP Server before then. See{" "}
              <a
                href="https://developer.salesforce.com/docs/platform/hosted-mcp-servers/references/reference/headless-360-mcp.html"
                target="_blank"
                rel="noopener noreferrer"
              >
                Salesforce migration guidance
              </a>
              .
            </Alert>
          )}
          <p className="mt-4">
            Use the same org for agent registration and sign-in. This flow does
            not cover scratch orgs.
          </p>
          {connection && (
            <details className="mt-5">
              <summary>View selected endpoint</summary>
              <code className="mt-3 block break-all">{connection.url}</code>
            </details>
          )}
        </>
      );
    case "salesforce-org":
      return (
        <>
          <SetupField
            field="salesforceDomain"
            label="Salesforce Domain (optional)"
            onBlur={() => {
              const domain = salesforceMyDomain(
                s.values.salesforceDomain,
                s.values.environment,
              );
              if (domain && domain.origin !== s.values.salesforceDomain)
                live.changeField({
                  field: "salesforceDomain",
                  value: domain.origin,
                });
            }}
            placeholder={
              s.values.environment === "sandbox"
                ? "example--uat.sandbox.my.salesforce.com"
                : "example.my.salesforce.com"
            }
          />
          <p className="mt-4">
            If your org requires signing in through its own domain, enter it
            here. Leave this blank to use standard login.
          </p>
        </>
      );
    case "app":
      return (
        <>
          {domainCorrection}
          <ExternalAction
            title="Open Salesforce"
            label="Open Salesforce"
            href={connection?.issuer}
            disabled={!connection}
          />
          <Note>
            You need <strong>Manage Headless Toolkit</strong> permission. A
            production org must also have usage-based billing enabled.
          </Note>
          <ExternalAction
            title="Salesforce registration instructions"
            label="Open registration instructions"
            href="https://help.salesforce.com/s/articleView?id=platform.headless_toolkit_app_register_third_party_agents.htm&type=5"
          />
          <InProvider
            actions={[
              <>
                Open the <strong>Headless Toolkit App</strong>.
              </>,
              <>
                Follow Salesforce’s instructions to register this MCP client as
                a third-party agent. Choose a provider (hosted) client so the
                registration supplies both a Consumer Key and Consumer Secret.
              </>,
              <>
                Set <strong>Redirect URL</strong> to the address below, then
                finish registering the agent. Registration creates the External
                Client App used by this connection.
              </>,
            ]}
          />
          {redirectUrl ? (
            <CopyValue label="Redirect URL" value={redirectUrl} />
          ) : (
            <CallbackUrlStatus
              label="redirect URL"
              isError={callback.isError}
              retry={() => callback.refetch()}
            />
          )}
          <Note>
            Speakeasy requests the <code>mcp_api</code> and{" "}
            <code>refresh_token</code> scopes when a person signs in.
          </Note>
        </>
      );
    case "activation":
      return (
        <>
          {s.values.salesforceServer === "headless-360" && (
            <Alert variant="warning">
              Salesforce will retire Headless 360 on March 8, 2027. Migrate to
              the Salesforce MCP Server before then.
            </Alert>
          )}
          <ExternalAction
            title="Prepare your Salesforce org"
            label="Open org preparation instructions"
            href="https://help.salesforce.com/s/articleView?id=platform.headless_toolkit_app_org_prep.htm&type=5"
          />
          {!!server?.prerequisites.length && (
            <Note>{server.prerequisites.join(" ")}</Note>
          )}
          <InProvider
            actions={[
              <>
                In <strong>Setup</strong>, enter <strong>MCP Servers</strong> in{" "}
                <strong>Quick Find</strong>, then select{" "}
                <strong>MCP Servers</strong> under <strong>API Catalog</strong>.
              </>,
              <>
                Find <strong>{server?.title}</strong> (
                <code>{s.values.salesforceServer}</code>).
              </>,
              <>
                Enable that server in the org where you’ll register the agent.
              </>,
            ]}
          />
          <p className="mt-4">Activation can take up to two minutes.</p>
        </>
      );
    default:
      return <></>;
  }
}
