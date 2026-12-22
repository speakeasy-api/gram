---
"server": patch
---

A remote MCP server's configured headers are now sent with every request, whichever credential the caller uses, and saving a header no longer creates a credential or changes the headers stored on one. Before, secret headers, `Authorization` and headers copied from the caller's request were left out once a credential was selected. When a credential sets a header with the same name, its value is used, and an OAuth token still replaces `Authorization`. A required header copied from the caller's request now applies to every credential. Credentials created from a server's headers before this change keep working and always send the server's current headers. The exception is a server that EMA serves directly: it stops offering such a credential when it has no `Authorization` header, including after that header is deleted or renamed. A server that has never had a credential can be used without signing in even if it has secret headers, and those headers are sent.
