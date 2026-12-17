import { useSetup } from "./setup-context";
import {
  GoogleOAuthAppTask,
  GoogleOAuthConsentTask,
  GoogleOAuthCredentialInstructions,
} from "./BigQueryTask";
import { CopyValue, ExternalAction, InProvider, Note, Section } from "./shared";
import { COMPUTE_ENGINE_MCP_URL, COMPUTE_ENGINE_SCOPE } from "./compute-engine";

const computeEngineApi =
  "https://console.cloud.google.com/apis/library/compute.googleapis.com";
const googleCloudBilling =
  "https://cloud.google.com/billing/docs/how-to/verify-billing-enabled#confirm_billing_is_enabled_on_a_project";
const googleCloudIam = "https://console.cloud.google.com/iam-admin/iam";

function AccessTask(): JSX.Element {
  return (
    <>
      <ExternalAction
        title="Verify billing"
        label="Verify billing"
        href={googleCloudBilling}
      >
        Select the Google Cloud project that will own this connection and
        confirm that billing is enabled.
      </ExternalAction>
      <ExternalAction
        title="Enable the Compute Engine API"
        label="Open Compute Engine API"
        href={computeEngineApi}
      >
        In the same project, enable the Compute Engine API if it is not active.
        There is no separate Compute Engine MCP switch.
      </ExternalAction>
      <CopyValue label="MCP server URL" value={COMPUTE_ENGINE_MCP_URL} />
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
              Add <strong>MCP Tool User</strong> and the least-privileged
              Compute Engine IAM roles required for the operations that person
              will perform.
            </>,
            <>
              Save the grant, then repeat these actions for every person who
              will connect.
            </>,
          ]}
        />
      </Section>
      <Note>
        Compute Engine access depends on each person’s effective IAM
        permissions. Ask your cloud security owner to choose
        operation-appropriate roles, such as Compute Viewer for read-only access
        or narrower roles for managing instances, disks, networks, and other
        resources. The wizard still requests Google’s Compute Engine management
        OAuth scope; the IAM roles determine which operations that identity can
        perform.
      </Note>
      <Note>
        If a person will create VMs that run as a service account, also grant
        them the Service Account User role on only that service account. Review{" "}
        <a
          href="https://docs.cloud.google.com/compute/docs/access/iam"
          target="_blank"
          rel="noopener noreferrer"
          className="underline"
        >
          Google’s Compute Engine IAM guidance
        </a>
        .
      </Note>
    </>
  );
}

export function ComputeEngineCredentialInstructions(): JSX.Element {
  return <GoogleOAuthCredentialInstructions scope={COMPUTE_ENGINE_SCOPE} />;
}

export function ComputeEngineTask(): JSX.Element {
  const { s } = useSetup();
  if (s.step === "access") return <AccessTask />;
  if (s.step === "consent")
    return (
      <GoogleOAuthConsentTask
        productName="Compute Engine"
        apiName="Compute Engine API"
        scope={COMPUTE_ENGINE_SCOPE}
      />
    );
  if (s.step === "app") return <GoogleOAuthAppTask />;
  return <></>;
}
