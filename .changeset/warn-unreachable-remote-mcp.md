---
"dashboard": patch
"server": patch
---

Adding a remote MCP server that Speakeasy can't connect to now shows a warning instead of blocking. The dashboard offers **Save anyway** after a failed connection check, and the Platform MCP explains the problem and adds the server when `register_remote_mcp` is called again with `force: true`. Invalid URLs, hosts that can't be found, and addresses blocked by network policy are still refused.
