---
"admin": patch
"server": patch
---

Code catalogue entries can declare an `oauth_client` secret slot that names a global OAuth issuer. An entry whose required slot has no global client in an environment is hidden from the catalogue there and installs of it are refused. The admin catalogue view and the Admin MCP `get_registry_entry` tool show each slot as set or missing.
