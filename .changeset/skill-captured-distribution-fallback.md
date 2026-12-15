---
"server": patch
"dashboard": patch
---

A skill distribution or MCP link that follows the latest version no longer falls back to a captured version when the skill has an authored version. It resolves only to a valid authored version. A skill with only captured versions still follows its newest valid captured version, and a pin can name any valid version. A distribution with nothing to serve stays listed, can be removed, and is revoked when its skill, plugin or assistant is removed. `skills.listDistributions` and the assistant skill attachments omit its `resolved_version_id`, and the dashboard shows a "No valid version" badge on it. `has_valid_version` follows the same rule, and an unpinned `skills.link` is refused when the skill has no version to serve. `skills.listLinks` reports `has_valid_version` on each link, and the dashboard shows the same badge on MCP skill links with nothing to serve. Adds the `skill-summary-repair` operator command, which resets summaries a capture wrote over an authored skill's summary.
