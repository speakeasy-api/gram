import { ExternalAction, Note, Section } from "./shared";

export function OmniTask(): JSX.Element {
  return (
    <>
      <p className="mb-6">
        Speakeasy configures this connection with Omni automatically. You do not
        need to create an OAuth app or provide an API token.
      </p>
      <ExternalAction
        title="Enable AI and MCP in Omni"
        label="Open Omni MCP guide"
        href="https://docs.omni.co/ai/mcp"
      >
        <p>
          Ask an Organization Admin to open Settings → General and turn on
          Enable AI. Then open Settings → AI → MCP and turn on MCP server. To
          use Omni Agent, generate or run queries, and search Omni docs, also
          open Settings → AI → AI Settings → Features and turn on Omni Agent.
        </p>
      </ExternalAction>
      <Section title="Confirm access">
        <p>
          Continue after an Organization Admin confirms that the required
          settings are enabled. If you belong to multiple Omni organizations,
          sign out of Omni and then sign in to the intended organization
          immediately before connecting. Confirm that organization on Omni’s
          authorization page.
        </p>
        <p>
          Omni controls tool groups separately. Review the{" "}
          <a
            href="https://docs.omni.co/ai/mcp/tools#tool-availability"
            target="_blank"
            rel="noopener noreferrer"
          >
            Omni tool availability settings ↗
          </a>{" "}
          and enable the groups your users need.
        </p>
      </Section>
      <Note>
        The connection test confirms tool discovery and displays the number of
        available tools without running them. After setup, open Inspect to
        review the individual tools available to your account.
      </Note>
    </>
  );
}
