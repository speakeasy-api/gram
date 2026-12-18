---
"server": patch
---

Claude Tag channels can now call proxied MCP servers and proxied gateway members through Speakeasy. A workload session issued for all of an issuer's servers is served as its assigned agent on those servers, using the shared credentials the agent may use and the connections its owner attached to it, instead of failing with "needs setup or a new sign-in". Hosted integrations keep their separate credential path.
