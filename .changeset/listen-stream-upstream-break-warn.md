---
"server": patch
---

A remote MCP server breaking off a listen stream mid-read, such as with an HTTP/2 stream reset, is logged as a warning instead of an error, the same as an upstream close. The client re-opens the stream, so it is not a fault of the proxy.
