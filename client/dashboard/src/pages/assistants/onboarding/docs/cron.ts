import type { IntegrationDoc } from "./index";

export const CRON_DOCS: IntegrationDoc = {
  slug: "cron",
  title: "Cron schedule",
  summary:
    "Run an assistant on a recurring schedule (every N minutes, daily, weekly, etc.).",
  body: `# Cron schedule trigger

Fires the assistant on a recurring UTC schedule. No credentials required; the trigger reuses the assistant's shared environment.

## Setup

\`create_trigger\` with \`definition_slug: "cron"\` and \`{ "schedule": "<cron expr>" }\`. Do NOT pass \`environment_id\`.

## Cron expressions

5-field, UTC: \`minute hour day-of-month month day-of-week\`.

Consecutive firings must be at least 5 minutes apart: \`* * * * *\`, \`*/2 * * * *\` and \`0,2 * * * *\` are refused. A project holds at most 100 triggers.

| Schedule | Expression |
|----------|------------|
| Every 5 minutes | \`*/5 * * * *\` |
| Hourly | \`0 * * * *\` |
| Daily 09:00 UTC | \`0 9 * * *\` |
| Weekdays 09:00 UTC | \`0 9 * * 1-5\` |
| Mondays 14:30 UTC | \`30 14 * * 1\` |
| Monthly midnight UTC | \`0 0 1 * *\` |

If the user gives a local time, ask the timezone and convert to UTC.

## Cron has no payload

The trigger only signals "now". Any work — fetching messages, summarizing, posting — must be in the assistant's instructions and tools. For a Slack-driven summary the assistant needs both a cron trigger and Slack configured via \`propose_slack_setup\` + \`request_slack_credentials\`. See \`docs("slack")\` for the credential setup.
`,
};
