---
"server": patch
---

Platform MCP result card links escape each route value as one dashboard path segment and check that the link stays under the dashboard URL. A route value or dashboard path with an empty, "." or ".." segment (literal or percent-encoded), a "/" or a "\" inside one segment, or a path outside the caller's organization projects produces no link to that page; the card falls back to the section index when one exists.
