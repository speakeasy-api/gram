---
"server": patch
---

The staff Admin MCP `describe_mcp_server_health` tool now answers for servers whose MCP sign-in has more than 50 clients. Long lists are cut at the cap with a flag and a total count, the most important clients come first, and client totals cover every client. Refusals now say whether the project or server was not found, the read failed, or the report could not be shown, and a dropped report is logged.
