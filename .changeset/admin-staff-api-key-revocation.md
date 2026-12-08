---
"server": minor
"admin": minor
---

Staff can revoke API keys from the admin app: one key by ID or full value, every key in some projects, or every key in some organizations. A new **Revoke API keys** page finds projects and organizations by name, lets staff pick several at once, marks the internal (Speakeasy staff) ones, and lists each selection's members on hover. It loads the matching live keys as soon as a target is picked, all selected, so staff can untick any to keep before revoking, and the organization Danger zone and project detail page link to it. Each revoked key is soft-deleted, loses its policy grants, and gets an `api_key:revoke` audit entry naming the staff operator. A request with a revoked key, on the API, an MCP server or hooks, now gets a 401 that says "api key has been revoked" and to create a new key in the dashboard, and an expired key says "api key has expired", instead of "api key not found".
