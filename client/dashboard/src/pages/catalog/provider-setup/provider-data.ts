import { steps, type State } from "./state";
export const setupPlanCopy = {
  "compute-engine": {
    introduction:
      "We’ll prepare Google Cloud access, create an OAuth client, sign in, and test the Compute Engine connection.",
    requirements:
      "You’ll need a Google Cloud project with billing enabled, permission to enable APIs and grant IAM roles, and access to configure the Google Auth platform. Each person signs in with their own Google Account and permissions.",
  },
  bigquery: {
    introduction:
      "We’ll prepare Google Cloud access, create an OAuth client, sign in, and test the BigQuery connection.",
    requirements:
      "You’ll need a Google Cloud project, permission to enable APIs and grant IAM roles, and access to configure the Google Auth platform. Each person signs in with their own Google Account and permissions.",
  },
  thoughtspot: {
    introduction:
      "We’ll register Speakeasy as a ThoughtSpot OAuth client, add its one-time credentials, sign in, and test the connection.",
    requirements:
      "You’ll need a ThoughtSpot administrator who can register an MCP client. Each person signs in with their own account, and you should know the exact ThoughtSpot instance this connection is intended to access.",
  },
  omni: {
    introduction:
      "We’ll enable Omni’s AI and MCP settings, sign in, and test the connection.",
    requirements:
      "You’ll need an Omni Organization Admin to enable AI, the MCP server, and Omni Agent for query and AI tools. Each person signs in with their own Omni account and permissions.",
  },
  "gc-ai": {
    introduction:
      "We’ll check GC AI’s MCP setting, use automatic registration, sign in, and test the connection.",
    requirements:
      "You’ll need a paid GC AI plan and a GC AI account. An organization admin must separately enable MCP under Settings > API before tools can run, but you can add the server and sign in first.",
  },
  pigment: {
    introduction:
      "We’ll enable Pigment MCP, add the generated workspace endpoint, allow the callback URL, sign in, and test the connection.",
    requirements:
      "You’ll need a Pigment Security Administrator, Workspace Administrator, or Primary Owner to enable MCP and authorize the callback URL. Each person signs in with their own Pigment account and existing permissions.",
  },
  pendo: {
    introduction:
      "We’ll choose your Pendo region, enable read-only MCP access, sign in, and test the connection.",
    requirements:
      "You’ll need a Pendo subscription admin to enable read-only MCP access. Each person signs in with their own Pendo account and existing permissions.",
  },
  hackerrank: {
    introduction:
      "We’ll confirm that HackerRank has enabled MCP access, sign in, and test the connection.",
    requirements:
      "You’ll need a HackerRank for Work account on an eligible plan and an account manager who can enable this limited-availability feature. Self-service subscription plans are not eligible.",
  },
  netsuite: {
    introduction:
      "We’ll prepare NetSuite MCP Standard Tools, identify your account, create a public OAuth integration, and test the connection.",
    requirements:
      "You’ll need a NetSuite administrator who can enable SuiteCloud features, install SuiteApps, configure a scoped non-Administrator role, and create an OAuth integration record.",
  },
  bamboohr: {
    introduction:
      "We’ll confirm AI Connectors access, identify your BambooHR account, create an OAuth app, and test the connection.",
    requirements:
      "You’ll need an active BambooHR account, an administrator who can enable AI Connectors for your audience, and access to create an app in the BambooHR developer portal. Each person signs in with their own BambooHR permissions.",
  },
  airtable: {
    introduction:
      "We’ll check whether an admin needs to allow the integration, sign in to Airtable, and test the connection.",
    requirements:
      "You’ll need an Airtable admin if your organization restricts third-party integrations. Each person signs in with their own Airtable account, and their existing base and interface permissions apply.",
  },
  clay: {
    introduction:
      "We’ll check Clay’s MCP client policy, use automatic registration, sign in, and test the connection.",
    requirements:
      "You’ll need a Clay workspace admin to allow dynamically registered MCP clients—or a teammate who can check the setting. Each person signs in with their own Clay account.",
  },
  greenhouse: {
    introduction:
      "We’ll walk you through adding Speakeasy as an MCP client in Greenhouse, signing in, and testing the connection.",
    requirements:
      "You’ll need a Greenhouse Site Admin to add the client and manage its scopes—or a teammate who can help. Greenhouse MCP is available on Core, Plus, and Pro tiers.",
  },
  lattice: {
    introduction:
      "We’ll walk you through adding an MCP server in Lattice, entering its Client ID here, and testing the connection.",
    requirements:
      "You’ll need a Lattice Integrations Admin to add the MCP server and register the exact callback URL. Each person signs in with their own Lattice credentials, and their existing permissions apply.",
  },
  okta: {
    introduction:
      "We’ll walk you through enabling Okta MCP, setting up an app, granting access, and testing the connection.",
    requirements:
      "You’ll need permission to configure an Okta app and grant its API scopes—or a teammate who can help.",
  },
  snowflake: {
    introduction:
      "We’ll walk you through creating or choosing an MCP server, granting access, setting up OAuth, and testing the connection.",
    requirements:
      "Have your existing agent’s database, schema, and name ready, along with a database and schema for the MCP server, a warehouse, and the usernames of the people who will connect. You’ll need permission to configure these—or teammates who can grant access and create the OAuth integration.",
  },
  github: {
    introduction:
      "We’ll walk you through setting up an OAuth app in GitHub, adding its credentials here, and testing the connection.",
    requirements:
      "You’ll need permission to manage OAuth apps in your GitHub organization—or a teammate who can help.",
  },
  slack: {
    introduction:
      "We’ll walk you through creating or configuring a Slack app, choosing its permissions, adding its credentials here, and testing the connection.",
    requirements:
      "You’ll need access to your Slack workspace and permission to manage an app—or a teammate who can help. Your workspace may also require app approval.",
  },
  salesforce: {
    introduction:
      "Choose a Salesforce MCP server, register an agent in the Headless Toolkit App, add its credentials, and test the connection.",
    requirements:
      "You’ll need Manage Headless Toolkit permission—or a teammate who can help—in an API-enabled production or sandbox org with Hosted MCP Servers available. Production orgs also require usage-based billing.",
  },
} satisfies Record<
  State["provider"],
  { introduction: string; requirements: string }
>;

export function usesAutomaticRegistration(
  provider: State["provider"],
): boolean {
  return (
    provider === "clay" ||
    provider === "greenhouse" ||
    provider === "airtable" ||
    provider === "hackerrank" ||
    provider === "gc-ai" ||
    provider === "omni" ||
    provider === "pendo" ||
    provider === "pigment"
  );
}

export const latticeScopes = [
  "offline_access",
  "mcp:employees.read",
  "mcp:feedback.read",
  "mcp:feedback.write",
  "mcp:goals.read",
  "mcp:goals.write",
  "mcp:grow.read",
  "mcp:meetings.read",
  "mcp:reviews.read",
  "mcp:reviews.write",
  "mcp:surveys.read",
  "mcp:updates.read",
  "mcp:updates.write",
];

const slackScopes = [
  "search:read.public",
  "search:read.private",
  "search:read.mpim",
  "search:read.im",
  "search:read.files",
  "search:read.users",
  "files:read",
  "emoji:read",
  "chat:write",
  "channels:history",
  "groups:history",
  "mpim:history",
  "im:history",
  "channels:write",
  "groups:write",
  "im:write",
  "mpim:write",
  "reactions:write",
  "reactions:read",
  "canvases:read",
  "canvases:write",
  "users:read",
  "users:read.email",
  "channels:read",
  "groups:read",
  "im:read",
  "mpim:read",
  "lists:read",
  "lists:write",
  "files:write",
];
export const scopesFor = (s: { values: { access: string } }): string[] =>
  s.values.access === "read"
    ? slackScopes.filter((x) => !x.includes(":write"))
    : slackScopes;

export function taskTitle(s: State): string {
  if (
    [
      "salesforce",
      "snowflake",
      "okta",
      "clay",
      "greenhouse",
      "lattice",
      "bamboohr",
      "airtable",
      "hackerrank",
      "gc-ai",
      "omni",
      "thoughtspot",
      "pendo",
      "pigment",
      "netsuite",
      "bigquery",
      "compute-engine",
    ].includes(s.provider)
  )
    return (
      steps(s).find((step) => step.id === s.step)?.title ?? "Salesforce setup"
    );
  if (s.step === "begin") return "Setup plan";
  if (s.step === "test") return "Connect and test";
  if (s.step === "credentials") return "Enter app credentials";
  if (s.provider === "github")
    return s.step === "organization"
      ? "Enter your GitHub organization"
      : "Set up OAuth app";
  return s.returnToTest
    ? "Review Slack permissions"
    : s.values.appChoice === "new"
      ? "Create your Slack app"
      : "Configure your Slack app";
}
