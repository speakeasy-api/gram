---
"server": patch
---

A role that can read only some MCP servers now sees those servers' addresses, tunnel status, and the remote, unproxied and tunneled servers behind them. These calls checked read access on every MCP server in the project. Such a role could open a server, but its addresses, tunnel and gateway lists came back refused, and the dashboard showed the server as having no URL and the MCP page as having no gateways. Each call now checks the servers involved: lists keep the entries the caller can read, and a tunnel can be read by anyone who can read a server that uses it, unless a block names one of those servers. A caller who can read every MCP server still sees every entry.
