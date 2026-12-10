---
"server": patch
---

Dynamic client registration now counts a request whose body read ran out of time as an internal error rather than a cancellation, on both MCP server and Platform MCP registration, and counts a client that disconnects while sending its body as a cancellation. The response for these rare requests changes to match. A failed token request for an authorization code that another client presents is now attributed to the client the code was issued to.
