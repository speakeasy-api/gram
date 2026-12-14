---
"server": patch
---

Connection Logs now record proxied requests that failed without a row. A stream or answer that goes idle before the server replies is `provider_unreachable`; one that breaks off or is too large is `provider_server_error`; a relay failure of Speakeasy's own is `internal_error`. A server that rejects a credential the app sent itself, passed on by the server's header settings, is recorded with the new reason `caller_credential_rejected`, which the person fixes in their app. A tool call answered with a JSON-RPC error and a 401 or 403 is now classified like other requests. A request that carried no credential still records nothing, and neither does an app that went away. What the app receives is unchanged. A new counter, `gram.remote_mcp.proxy.unrecorded_failures`, counts failed requests that still write no row, by why.
