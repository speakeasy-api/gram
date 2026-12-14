---
"server": minor
---

Add the organization setting "Block public MCP servers that use stored secrets" (DNO-1697). While it is on, a server that uses stored secrets cannot be made public, and anonymous callers of a public MCP server are refused before any stored secret is used. For a server over a toolset, stored secrets are the secrets in its environments, and the refusal covers tools and resources. For a server over a remote MCP server, they are headers stored as secrets and fixed `Authorization` headers, and the refusal covers every request, including through a gateway without sign-in. Callers from the organization are not affected. The setting is on for new organizations. Existing organizations keep today's behaviour until an admin turns it on. Organization admins change it through `productFeatures.set` with `public_secret_servers_blocked`.
