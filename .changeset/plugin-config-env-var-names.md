---
"server": patch
---

Generated plugin configurations validate public MCP server environment variable names against `^[A-Za-z_][A-Za-z0-9_]{0,127}$` and namespace them under `SPEAKEASY_MCP_<SERVER_SLUG>_<HASH>_<NAME>`. Stored variable names outside that grammar are omitted from generated configs (no header and no environment lookup), logged as a warning, and listed as skipped with a reason in generated READMEs so other servers, plugins, and hooks publish normally. Generated marketplace and direct-download Cursor and Codex READMEs list the prefixed variable names, and installers export those prefixed variables with their credential values before starting Cursor, Codex, or OpenCode. Generated bash, PowerShell, and Python plugin scripts quote interpolated values using language-specific quoters.
