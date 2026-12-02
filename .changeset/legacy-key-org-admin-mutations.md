---
"server": patch
---

Ordinary API keys can no longer change how an organization is administered. Creating, changing or deleting roles, changing member roles, directory role mappings and review, MCP server audiences, access challenge resolutions, and the organization's AI and device integration settings now return 403 to an ordinary API key, including one bound to a single project. Use a signed-in organization admin for these changes. Agent API keys keep the permissions their grants give them.

For workload identities, an ordinary API key can still manage its own project's tier with `project_scoped`. It now gets 403 when it writes the organization tier, creates a device join token, or sets the agent of a subject that the organization tier or another project also admits. Reads and the remaining project-tier operations are unchanged.
