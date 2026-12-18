import { ExternalAction, Note, Section } from "./shared";

export function GCAITask(): JSX.Element {
  return (
    <>
      <p className="mb-6">
        Speakeasy registers this connection with GC AI automatically using
        confidential dynamic client registration (DCR). You do not need to
        create an OAuth app or enter credentials.
      </p>
      <ExternalAction
        title="Open GC AI MCP instructions"
        label="Open GC AI MCP instructions"
        href="https://docs.gc.ai/api-reference/mcp/connecting"
      >
        <p>
          GC AI MCP requires a paid plan. Free-trial and no-plan accounts see an
          upgrade page when they connect. Separately, ask a GC AI organization
          admin to enable MCP under <strong>Settings → API</strong>.
        </p>
      </ExternalAction>
      <Section title="Enable MCP">
        <p>
          You can add this server and sign in before MCP is enabled. Until an
          organization admin enables it, tool calls will tell you to ask an
          admin. Each person signs in with their own GC AI account.
        </p>
      </Section>
      <Section title="Verify access after setup">
        <p>
          After an admin enables MCP, a safe read-only check is{" "}
          <strong>List my GC AI projects</strong>, which uses{" "}
          <code>get_projects</code>. Run it only when you choose to verify
          access after setup.
        </p>
      </Section>
      <Note>
        The connection test only discovers the tools available to your account;
        it does not run GC AI tools. Automatic setup reuses a matching enabled
        confidential DCR credential for this endpoint.
      </Note>
    </>
  );
}
