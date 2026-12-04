---
"server": patch
---

Outbound requests to tenant-supplied URLs apply stricter network rules. OAuth protected-resource discovery requires an https resource URL and follows only https redirects without credentials, up to 10 hops. The hosted MCP catalog address is reachable only over https on port 443 at the catalog domain, which `GRAM_REMOTE_MCP_CATALOG_DOMAIN` sets (default `catalog.speakeasy.com`). Guarded HTTP clients ignore proxy environment variables. `GRAM_DISALLOWED_CIDR_BLOCKS` adds ranges to the default block list. MCP client registration and token requests and tool client-credentials token requests do not follow redirects.
