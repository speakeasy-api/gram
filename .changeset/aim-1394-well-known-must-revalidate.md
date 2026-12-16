---
"server": patch
---

MCP sign-in metadata now changes for clients within about a minute. Before, a cache in front of Speakeasy could keep serving the old authorization server for hours after a change such as switching sign-in mode.
