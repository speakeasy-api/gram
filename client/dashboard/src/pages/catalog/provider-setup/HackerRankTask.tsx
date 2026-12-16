import { ExternalAction, Note, Section } from "./shared";

export function HackerRankTask(): JSX.Element {
  return (
    <>
      <p className="mb-6">
        Speakeasy registers this connection with HackerRank automatically using
        dynamic client registration (DCR). You do not need to create an OAuth
        app or provide an API token.
      </p>
      <ExternalAction
        title="Request HackerRank MCP access"
        label="Open HackerRank MCP guide"
        href="https://support.hackerrank.com/articles/8039945418-hackerrank-mcp"
      >
        <p>
          HackerRank MCP is in limited availability. Ask your HackerRank account
          manager to enable it for your HackerRank for Work account before you
          sign in. The feature is not available on self-service subscription
          plans.
        </p>
      </ExternalAction>
      <Section title="Confirm access">
        <p>
          Continue after your account manager confirms that HackerRank MCP is
          enabled. Each person signs in with their own HackerRank for Work
          account.
        </p>
      </Section>
      <Note>
        The connection test lists the tools available to your account without
        running them. Review those tools and your HackerRank permissions before
        enabling access for users.
      </Note>
    </>
  );
}
