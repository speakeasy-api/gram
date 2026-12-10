---
"server": patch
---

A proxied MCP server request that fails before the server answers, for example because the server cannot be reached or does not answer in time, is now recorded in Connection Logs on `initialize`, `tools/list` and every other request, not only on tool calls. Notifications, which are owed no reply, are not recorded. When Connection Logs records the failure, the error the app receives, on these requests and on tool calls, ends with the reference that finds the row.
