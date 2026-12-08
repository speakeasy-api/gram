---
"dashboard": patch
---

The role editor now lists each project's gateways in their own Gateways group, so a role can be given View on a gateway the same way as from the gateway's Team access tab.

Adding a server or gateway (the remote, tunnel and existing-source forms, and the New gateway card on the Add MCP server page) now needs permission to manage every MCP server in the project, the same check the server applies when creating one. Before, permission to manage any one server showed these options, and creating then failed with "permission denied". Uploading an OpenAPI document and writing functions stay available to project writers.
