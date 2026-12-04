---
"server": patch
"dashboard": patch
---

The MCP install page override URL must be an `https` URL on a DNS host name (no IP literal or user information), with a port of at most 65535, and only printable ASCII characters (no spaces or backslashes, valid percent escapes). `mcpMetadata.set` returns 400 for any other value, and the install page renders the default page for a stored value that fails the check. The redirect goes to the stored URL as saved, without the visitor's query string. A session-gated install page (a private server or a gateway) requires `project:read` on the server's project and `mcp:read` on the server, the grants the management API asks for to read it; other visitors see the not-found page. The dashboard checks the override value with the same rules and leaves an invalid stored value out of a save.
