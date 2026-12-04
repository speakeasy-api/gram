---
"server": patch
---

Hosted MCP requests carrying the `Gram-Environment` or `Speakeasy-AI-Environment` header require `environment:read` on the selected environment unless that environment is already attached to what is being called: the serving toolset's default or linked environment, the fronting MCP server's environment, or the calling assistant's environment for that server. Callers outside RBAC enforcement are restricted to attached environments, and unreadable or unknown environment slugs receive identical forbidden responses.
