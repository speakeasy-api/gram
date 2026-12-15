---
"server": patch
---

A hosted MCP request refused for its `Gram-Environment` header selection now logs a warning with the reason and the project, toolset and MCP server it called. The warning names the selected environment only when the header matches a live environment in the project, so any other header value stays out of the log. Responses are unchanged.
