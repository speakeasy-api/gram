---
"server": patch
---

Connection Logs now name where a failure came from when Speakeasy knows for certain it did not happen at the provider: Speakeasy itself (a saved sign-in it could not read, its own error on a provider callback or a sign-in check, or its tunnel gateway refusing to forward) or the MCP server (a sign-in check it refused with 401 or 403). Every other failure shows the same source as before.
