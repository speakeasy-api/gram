---
"server": patch
---

HTTP tool calls set only the header and query parameters the tool declares. Reserved headers (`Authorization`, `Cookie`, `Host`, `Content-Type`, hop-by-hop headers, `Forwarded`, `X-Real-Ip`, and the `Proxy-*` and `X-Forwarded-*` families) and the header or query names of a tool's API key security schemes belong to the gateway: they are left out of tool input schemas, callers are not asked for them, and a tool call never sets them. An operation that declares `security: []` has no security requirements. An object-valued query argument may contain only the members listed in the plain `properties` of its parameter, and a call whose exploded object serializes to a reserved or sibling parameter name is refused. A call to a tool whose input schema does not compile, or whose body is not a single JSON value, is refused.
