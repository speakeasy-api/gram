---
"server": patch
---

When an agent adds a remote MCP server by URL through the Platform MCP, inspection now reads the server's sign-in metadata by the same rules as identity provider attachment. It reports automatic client registration only where the provider's metadata can be used. A server that names an authorization server whose metadata is unusable or unreachable is reported as using OAuth that needs dashboard setup, instead of as having incomplete metadata.
