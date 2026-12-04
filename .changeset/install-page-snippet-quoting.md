---
"server": patch
---

The hosted MCP install page builds every copyable snippet on the server: shell arguments are single-quoted, JSON is produced by an encoder, and TOML strings are escaped. Every environment variable name in a snippet matches `^[A-Za-z_][A-Za-z0-9_]{0,127}$`; a display name that does not convert to one appears as `MCP_VARIABLE_<n>`. `mcpMetadata.set` requires a newly written user-provided variable name to match `^[A-Za-z0-9_.-]{1,255}$`, and a newly written header display name to be at most 128 characters and form a valid HTTP header name; other requests receive 400. Names already stored are accepted as stored.
