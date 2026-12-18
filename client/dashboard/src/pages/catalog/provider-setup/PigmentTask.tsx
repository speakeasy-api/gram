import { useEffect } from "react";
import { Check } from "lucide-react";
import { useNewRemoteSessionClientCallbackUrl } from "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js";
import { Alert } from "@/components/ui/Alert";
import { useSetup } from "./setup-context";
import {
  pigmentConnection,
  pigmentCustomClientGuide,
  pigmentGuide,
} from "./pigment";
import {
  CallbackUrlStatus,
  Choices,
  CopyValue,
  ExternalAction,
  InProvider,
  Note,
  SetupField,
} from "./shared";

export function PigmentTask(): JSX.Element {
  const { s, live, dispatch } = useSetup();
  const callback = useNewRemoteSessionClientCallbackUrl();
  const redirect = s.saved ? live.callbackUrl : callback.data?.callbackUrl;
  const connection = pigmentConnection(s.values);
  useEffect(() => {
    if (!redirect || redirect === s.values.pigmentCallbackUrl) return;
    const confirmationChanged = s.values.pigmentCallbackAllowed === "confirmed";
    live.changeField({
      field: "pigmentCallbackUrl",
      value: redirect,
    });
    if (confirmationChanged) dispatch({ type: "goto", step: "client" });
  }, [
    dispatch,
    live,
    redirect,
    s.values.pigmentCallbackAllowed,
    s.values.pigmentCallbackUrl,
  ]);

  if (s.step === "enable")
    return (
      <>
        <ExternalAction
          title="Enable Pigment MCP"
          label="Open Pigment MCP documentation"
          href={pigmentGuide}
        >
          <p>Open Pigment’s official MCP setup guide in a new tab.</p>
        </ExternalAction>
        <InProvider
          actions={[
            <>
              As a Security Administrator, Workspace Administrator, or Primary
              Owner, open <strong>Settings → Integrations → MCP</strong>.
            </>,
            <>
              Turn on <strong>MCP (Model Context Protocol)</strong> for this
              workspace.
            </>,
            <>
              Review application permissions and AI data access before people
              connect. Existing Pigment permissions continue to apply.
            </>,
          ]}
        />
      </>
    );

  if (s.step === "workspace")
    return (
      <>
        <p>
          Pigment generates a unique MCP endpoint for each workspace and
          environment. Copy the complete generated URL from Pigment and paste it
          below.
        </p>
        <SetupField
          field="pigmentWorkspaceUrl"
          label="Generated Pigment MCP URL"
          placeholder="https://pigment.app/api/mcp/public/…"
        />
        {connection && (
          <CopyValue label="MCP server URL" value={connection.url} />
        )}
        <Note>
          Use a separate generated URL and connection for every workspace.
        </Note>
      </>
    );

  if (s.step === "client")
    return (
      <>
        <ExternalAction
          title="Allow Speakeasy as an MCP client"
          label="Open Pigment MCP documentation"
          href={pigmentCustomClientGuide}
        >
          <p>
            A Pigment administrator must register Speakeasy’s callback before
            automatic OAuth registration and sign-in.
          </p>
        </ExternalAction>
        <InProvider
          actions={[
            <>
              In <strong>Settings → Integrations → MCP</strong>, add a new MCP
              client for this workspace.
            </>,
            <>
              Choose <strong>Static URL</strong> and add the callback below.
            </>,
            <>Save the MCP client in Pigment.</>,
          ]}
        />
        {redirect ? (
          <CopyValue label="Callback URL" value={redirect} />
        ) : (
          <CallbackUrlStatus
            label="callback URL"
            isError={callback.isError}
            retry={() => callback.refetch()}
          />
        )}
        {redirect && (
          <Choices
            field="pigmentCallbackAllowed"
            label="Callback allowlist"
            options={[
              {
                value: "confirmed",
                icon: Check,
                title: "Callback URL added",
                description:
                  "I confirmed that a Pigment administrator saved this callback URL.",
              },
            ]}
          />
        )}
        {s.errors.pigmentCallbackAllowed && (
          <Alert variant="error">{s.errors.pigmentCallbackAllowed}</Alert>
        )}
      </>
    );

  return <></>;
}
