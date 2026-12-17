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
import { BIGQUERY_MCP_URL, BIGQUERY_SCOPE } from "./bigquery";

const bigQueryApi =
  "https://console.cloud.google.com/apis/library/bigquery.googleapis.com";
const googleCloudIam = "https://console.cloud.google.com/iam-admin/iam";
const googleAuthPlatform = "https://console.cloud.google.com/auth";

function AccessTask(): JSX.Element {
  return (
    <>
      <ExternalAction
        title="Enable the BigQuery API"
        label="Open BigQuery API"
        href={bigQueryApi}
      >
        Select the Google Cloud project that will own this connection. If the
        BigQuery API is not active, enable it. There is no separate BigQuery MCP
        switch.
      </ExternalAction>
      <CopyValue label="MCP server URL" value={BIGQUERY_MCP_URL} />
      <Section title="Grant access to each connecting person">
        <ExternalAction
          title="Open project IAM"
          label="Open Google Cloud IAM"
          href={googleCloudIam}
        />
        <InProvider
          actions={[
            <>
              Select <strong>Grant access</strong> and enter the person’s Google
              Account email address.
            </>,
            <>
              Add <strong>MCP Tool User</strong>,{" "}
              <strong>BigQuery Job User</strong>, and{" "}
              <strong>BigQuery Data Viewer</strong>.
            </>,
            <>
              Save the grant, then repeat these actions for every person who
              will connect.
            </>,
          ]}
        />
      </Section>
      <Note>
        For narrower data access, ask your cloud security owner to review
        dataset-level grants and the discovery permissions BigQuery MCP needs.
      </Note>
    </>
  );
}

export function GoogleOAuthConsentTask({
  productName,
  apiName,
  scope,
}: {
  productName: string;
  apiName: string;
  scope: string;
}): JSX.Element {
  return (
    <>
      <ExternalAction
        title="Configure the Google Auth platform"
        label="Open Google Auth platform"
        href={googleAuthPlatform}
      >
        Use the same Google Cloud project. Configure Branding, Audience, and
        Data Access before creating the OAuth client.
      </ExternalAction>
      <Section title="Configure branding and contacts">
        <Note>
          A Google OAuth consent screen cannot be removed after it is
          configured. Before continuing, obtain an approved, monitored contact
          address from your application or cloud security owner.
        </Note>
        <InProvider
          actions={[
            <>
              Open <strong>Branding</strong>. If Google Auth platform is not
              configured, select <strong>Get Started</strong>.
            </>,
            <>
              Enter an app name, such as{" "}
              <strong>Speakeasy AI Control Plane</strong>, and choose a
              monitored user support email.
            </>,
            <>
              Enter the monitored developer contact email. Review and accept the
              Google API Services User Data Policy only after the appropriate
              application, cloud security, or legal owner approves it.
            </>,
          ]}
        />
      </Section>
      <Section title="Choose the audience">
        <InProvider
          actions={[
            <>
              Open <strong>Audience</strong>. Choose <strong>Internal</strong>{" "}
              only when the project belongs to a Google Cloud organization and
              every connecting person is a member through Google Workspace or
              Cloud Identity; otherwise choose <strong>External</strong>.
            </>,
            <>
              For an External app in <strong>Testing</strong>, add every
              connecting person under <strong>Test users</strong>. Testing
              authorizations expire after seven days.
            </>,
            <>
              For ongoing External use, open <strong>Audience</strong>, select{" "}
              <strong>Publish app</strong>, and confirm. Complete Google’s
              verification separately if it is required for the {productName}{" "}
              scope.
            </>,
          ]}
        />
      </Section>
      <Section title={`Add ${productName} data access`}>
        <CopyValue label="OAuth scope" value={scope} />
        <InProvider
          actions={[
            <>
              For an External app, open <strong>Data Access</strong> and select
              <strong> Add or Remove Scopes</strong>.
            </>,
            <>
              Search for <strong>{apiName}</strong>, select the scope shown
              above (or add it manually), then select <strong>Update</strong>{" "}
              and <strong>Save</strong>.
            </>,
          ]}
        />
      </Section>
      <Note>
        Google may require branding or sensitive-scope verification before an
        External app can be used broadly. Follow the status in Branding and
        Verification Center, or ask your application or cloud security owner.
      </Note>
    </>
  );
}

export function GoogleOAuthAppTask(): JSX.Element {
  const callback = useNewRemoteSessionClientCallbackUrl(undefined, undefined, {
    throwOnError: false,
  });
  const redirect = callback.data?.callbackUrl;

  return (
    <>
      <ExternalAction
        title="Create a Google OAuth client"
        label="Open Google Auth platform"
        href={googleAuthPlatform}
      >
        Create a Web application client and register Speakeasy’s exact redirect
        URL.
      </ExternalAction>
      <Section title="Create the client">
        {redirect ? (
          <CopyValue label="Authorized redirect URI" value={redirect} />
        ) : (
          <CallbackUrlStatus
            label="redirect URL"
            isError={callback.isError}
            retry={callback.refetch}
          />
        )}
        <InProvider
          actions={[
            <>
              Open <strong>Clients</strong>, select{" "}
              <strong>Create client</strong>, and choose{" "}
              <strong>Web application</strong>.
            </>,
            <>
              Enter a recognizable name, such as{" "}
              <strong>Speakeasy AI Control Plane</strong>.
            </>,
            <>
              Under <strong>Authorized redirect URIs</strong>, add the exact URL
              shown above.
            </>,
            <>
              Select <strong>Use this client for an AI-powered agent</strong>,
              then select <strong>Create</strong>.
            </>,
            <>
              Copy the <strong>Client ID</strong> and one-time{" "}
              <strong>Client secret</strong> to a secure location.
            </>,
          ]}
        />
      </Section>
    </>
  );
}

export function GoogleOAuthCredentialInstructions({
  scope,
}: {
  scope: string;
}): JSX.Element {
  return (
    <>
      <InProvider
        actions={[
          <>
            In Google Auth platform, open <strong>Clients</strong> and select
            the Web application client you created.
          </>,
          <>
            Paste its <strong>Client ID</strong> and{" "}
            <strong>Client secret</strong> below. Google requires both values.
          </>,
        ]}
      />
      <CopyValue label="OAuth scope used by this connection" value={scope} />
    </>
  );
}

export function BigQueryCredentialInstructions(): JSX.Element {
  return <GoogleOAuthCredentialInstructions scope={BIGQUERY_SCOPE} />;
}

export function BigQueryTask(): JSX.Element {
  const { s } = useSetup();
  if (s.step === "access") return <AccessTask />;
  if (s.step === "consent")
    return (
      <GoogleOAuthConsentTask
        productName="BigQuery"
        apiName="BigQuery API"
        scope={BIGQUERY_SCOPE}
      />
    );
  if (s.step === "app") return <GoogleOAuthAppTask />;
  return <></>;
}
