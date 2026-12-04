---
"server": patch
"dashboard": patch
---

`access.requestAccess` now derives stored access request resource labels on the server from the resolved resource inside the caller's organization rather than persisting the client-supplied `resource_name`, refuses resource IDs that do not resolve in the organization, and labels wildcard selectors as "Every resource" across API responses, Slack cards, and the dashboard.
